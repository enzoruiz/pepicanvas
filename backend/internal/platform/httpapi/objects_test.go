package httpapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/enzoruiz/pepicanvas/backend/internal/access"
	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/ingress"
)

// createText is a create_text request placing the text box at 10,20 with
// 300x80 and the default rotation.
func createText(op, content string, size int) map[string]any {
	return map[string]any{
		"operation_id": op,
		"type":         "create_text",
		"mutation":     map[string]any{"content": content, "size": size, "x": 10, "y": 20, "width": 300, "height": 80},
	}
}

// setText is a set_text request under the lock session lock; an empty lock
// leaves lock_session_id out.
func setText(op, lock, object, content string, size int) map[string]any {
	body := map[string]any{
		"operation_id": op,
		"type":         "set_text",
		"mutation":     map[string]any{"object_id": object, "content": content, "size": size},
	}
	if lock != "" {
		body["lock_session_id"] = lock
	}
	return body
}

// mutateObject posts one object mutation to the canvas at path with the
// session and CSRF token of s.
func (e *env) mutateObject(s signedIn, path string, body any, extra ...option) *http.Response {
	e.t.Helper()
	opts := append([]option{withSession(s.token), withCSRF(s.csrf)}, extra...)
	return e.do(http.MethodPost, path+"/objects/mutations", body, opts...)
}

// expectMutated checks a confirmed object mutation answer has exactly its
// three fields and returns the object ID.
func expectMutated(t *testing.T, res *http.Response, revision, z int) string {
	t.Helper()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("object mutation status = %d, want 200", res.StatusCode)
	}
	got := decode(t, res)
	id, _ := got["object_id"].(string)
	if id == "" || got["revision"] != float64(revision) || got["z"] != float64(z) || len(got) != 3 {
		t.Fatalf("object mutation body = %v, want revision %d, z %d, and an object ID", got, revision, z)
	}
	return id
}

// snapshotObjects returns the objects of the canvas at path as s reads them.
func (e *env) snapshotObjects(s signedIn, path string) []map[string]any {
	e.t.Helper()
	res := e.do(http.MethodGet, path, nil, withSession(s.token))
	if res.StatusCode != http.StatusOK {
		e.t.Fatalf("GET %s = %d", path, res.StatusCode)
	}
	var body struct {
		Objects []map[string]any `json:"objects"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		e.t.Fatal(err)
	}
	return body.Objects
}

// expectText checks the canvas at path holds exactly one object per want,
// in order, each a text object with the given content and size in the
// create_text box.
func (e *env) expectTexts(s signedIn, path string, want ...[2]any) {
	e.t.Helper()
	objects := e.snapshotObjects(s, path)
	if len(objects) != len(want) {
		e.t.Fatalf("objects = %v, want %d", objects, len(want))
	}
	for i, o := range objects {
		if o["kind"] != "text" || o["content"] != want[i][0] || o["size"] != float64(want[i][1].(int)) ||
			o["x"] != float64(10) || o["y"] != float64(20) || o["width"] != float64(300) || o["height"] != float64(80) || o["rotation"] != float64(0) {
			e.t.Fatalf("object %d = %v, want text %q size %v", i, o, want[i][0], want[i][1])
		}
	}
}

// S4, S3, S19: 500 code points and the sizes 12 and 200 are accepted, line
// breaks are kept as written, and owner and moderator both create text with
// the default rotation. Each answer is the revision, the object, and its z.
func TestCreateTextAcceptsTheInclusiveLimits(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	moderatorID := e.register("op-http-txt-reg-mod001", "moderator@example.com")
	e.moderators.Store([2]string{alice.tenantID, string(moderatorID)}, true)
	moderator := e.signIn("moderator@example.com")

	longest := strings.Repeat("a", canvas.MaxTextCharacters)
	// 500 code points of four bytes each: the limit counts characters.
	wide := strings.Repeat("😀", canvas.MaxTextCharacters)
	lines := "first line\n\n  indented third\n"
	for i, c := range []struct {
		s       signedIn
		content string
		size    int
	}{
		{alice.signedIn, longest, canvas.MinTextSize},
		{alice.signedIn, wide, canvas.MaxTextSize},
		{moderator, lines, 48},
	} {
		res := e.mutateObject(c.s, alice.path, createText("op-http-txt-ok-00"+string(rune('1'+i)), c.content, c.size))
		expectMutated(t, res, i+1, i+1)
	}
	e.expectApplies(3)
	e.expectTexts(alice.signedIn, alice.path, [2]any{longest, 12}, [2]any{wide, 200}, [2]any{lines, 48})

	rotated := createText("op-http-txt-ok-004", "rotated", 30)
	rotated["mutation"].(map[string]any)["rotation"] = 15.5
	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, rotated), 4, 4)
	if got := e.snapshotObjects(alice.signedIn, alice.path)[3]["rotation"]; got != 15.5 {
		t.Fatalf("rotation = %v, want 15.5", got)
	}
}

// S5: invalid text, sizes, envelopes, and types are refused with
// bad_request before the lock lookup and the store, so nothing is created
// or changed and the operation ID stays unused.
func TestInvalidObjectMutationsAreRejectedWithoutEffect(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-seed01", "seed", 48)), 1, 1)
	calls := e.canvases.ApplyCalls()

	const reused = `"operation_id":"op-http-txt-bad001"`
	box := `"x":10,"y":20,"width":300,"height":80`
	create := func(mutation string) string {
		return `{` + reused + `,"type":"create_text","mutation":{` + mutation + `}}`
	}
	// The set_text cases carry a lock session: this env has no lock
	// service, so reaching the lock lookup would answer lock_unavailable.
	set := func(mutation string) string {
		return `{` + reused + `,"lock_session_id":"pls_00000000000000000000000000000000","type":"set_text","mutation":{` + mutation + `}}`
	}
	for name, raw := range map[string]string{
		"501 characters":            create(`"content":"` + strings.Repeat("a", 501) + `","size":48,` + box),
		"501 wide characters":       create(`"content":"` + strings.Repeat("😀", 501) + `","size":48,` + box),
		"empty content":             create(`"content":"","size":48,` + box),
		"only spaces":               create(`"content":"   ","size":48,` + box),
		"only white space":          create(`"content":" \n\t\r\n ","size":48,` + box),
		"size 11":                   create(`"content":"hello","size":11,` + box),
		"size 201":                  create(`"content":"hello","size":201,` + box),
		"fractional size":           create(`"content":"hello","size":12.5,` + box),
		"string size":               create(`"content":"hello","size":"48",` + box),
		"null size":                 create(`"content":"hello","size":null,` + box),
		"missing size":              create(`"content":"hello",` + box),
		"missing content":           create(`"size":48,` + box),
		"null content":              create(`"content":null,"size":48,` + box),
		"missing x":                 create(`"content":"hello","size":48,"y":20,"width":300,"height":80`),
		"missing y":                 create(`"content":"hello","size":48,"x":10,"width":300,"height":80`),
		"missing width":             create(`"content":"hello","size":48,"x":10,"y":20,"height":80`),
		"missing height":            create(`"content":"hello","size":48,"x":10,"y":20,"width":300`),
		"zero width":                create(`"content":"hello","size":48,"x":10,"y":20,"width":0,"height":80`),
		"rotation 360":              create(`"content":"hello","size":48,` + box + `,"rotation":360`),
		"NUL in content":            create(`"content":"a\u0000b","size":48,` + box),
		"unknown mutation field":    create(`"content":"hello","size":48,` + box + `,"color":"red"`),
		"style field":               create(`"content":"hello","size":48,` + box + `,"font":"Comic Sans"`),
		"kind field":                create(`"content":"hello","size":48,` + box + `,"kind":"image"`),
		"unknown envelope field":    `{` + reused + `,"type":"create_text","mutation":{"content":"hello","size":48,` + box + `},"objects":[]}`,
		"unknown type":              `{` + reused + `,"type":"delete_everything","mutation":{}}`,
		"empty type":                `{` + reused + `,"type":"","mutation":{"content":"hello","size":48,` + box + `}}`,
		"type in another case":      `{` + reused + `,"type":"CREATE_TEXT","mutation":{"content":"hello","size":48,` + box + `}}`,
		"missing type":              `{` + reused + `,"mutation":{"content":"hello","size":48,` + box + `}}`,
		"missing mutation":          `{` + reused + `,"type":"create_text"}`,
		"null mutation":             `{` + reused + `,"type":"create_text","mutation":null}`,
		"mutation not an object":    `{` + reused + `,"type":"create_text","mutation":["hello",48]}`,
		"trailing mutation data":    `{` + reused + `,"type":"create_text","mutation":{"content":"hello","size":48,` + box + `}} {}`,
		"missing operation ID":      `{"type":"create_text","mutation":{"content":"hello","size":48,` + box + `}}`,
		"empty operation ID":        `{"operation_id":"","type":"create_text","mutation":{"content":"hello","size":48,` + box + `}}`,
		"non-string lock session":   `{` + reused + `,"lock_session_id":7,"type":"create_text","mutation":{"content":"hello","size":48,` + box + `}}`,
		"empty body":                ``,
		"not an object":             `["create_text"]`,
		"oversized":                 create(`"content":"` + strings.Repeat("a", 5000) + `","size":48,` + box),
		"set_text 501 characters":   set(`"object_id":"obj-fake-1","content":"` + strings.Repeat("a", 501) + `","size":48`),
		"set_text empty content":    set(`"object_id":"obj-fake-1","content":"","size":48`),
		"set_text only spaces":      set(`"object_id":"obj-fake-1","content":"  \n ","size":48`),
		"set_text size 11":          set(`"object_id":"obj-fake-1","content":"hello","size":11`),
		"set_text size 201":         set(`"object_id":"obj-fake-1","content":"hello","size":201`),
		"set_text missing object":   set(`"content":"hello","size":48`),
		"set_text missing size":     set(`"object_id":"obj-fake-1","content":"hello"`),
		"set_text missing content":  set(`"object_id":"obj-fake-1","size":48`),
		"set_text malformed object": set(`"object_id":"obj fake","content":"hello","size":48`),
		"set_text unknown field":    set(`"object_id":"obj-fake-1","content":"hello","size":48,"x":10`),
	} {
		t.Run(name, func(t *testing.T) {
			expectError(t, e.mutateObject(alice.signedIn, alice.path, nil, withBody("application/json", raw)), http.StatusBadRequest, "bad_request")
			if got := e.canvases.ApplyCalls(); got != calls {
				t.Fatalf("Apply calls = %d, want %d", got, calls)
			}
			e.expectApplies(1)
			e.expectTexts(alice.signedIn, alice.path, [2]any{"seed", 48})
		})
	}
	expectError(t, e.mutateObject(alice.signedIn, alice.path, nil, withBody("text/plain", create(`"content":"hello","size":48,`+box))), http.StatusBadRequest, "bad_request")
	e.expectApplies(1)

	// No rejected request retained the operation ID.
	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-bad001", "after", 48)), 2, 2)
}

// S7: editing text needs the object's lock; without a lock session the
// edit is refused before the store and the text is unchanged. Reading
// (selecting) needs no lock.
func TestSetTextWithoutALockIsRefused(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	object := expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-lock01", "before", 48)), 1, 1)

	expectError(t, e.mutateObject(alice.signedIn, alice.path, setText("op-http-txt-lock02", "", object, "after", 60)), http.StatusConflict, "not_lock_holder")
	if got := e.canvases.ApplyCalls(); got != 1 {
		t.Fatalf("Apply calls = %d, want 1", got)
	}
	e.expectTexts(alice.signedIn, alice.path, [2]any{"before", 48})

	// A lock session needs the lock service.
	expectError(t, e.mutateObject(alice.signedIn, alice.path, setText("op-http-txt-lock03", "pls_00000000000000000000000000000000", object, "after", 60)),
		http.StatusServiceUnavailable, "lock_unavailable")
	e.expectApplies(1)
}

// S6, S7, S8, S10 with the lock service: only the session holding the
// object's lease edits it; another session, an unknown or ended session,
// and a malformed session ID are refused without a write, and the last
// confirmed text stays. A missing object or another tenant's object is the
// shared forbidden answer, which names nothing of it.
func TestSetTextCommitsOnlyForTheLockHolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		path := p.alice.path
		object := expectMutated(t, e.mutateObject(p.alice.signedIn, path, createText("op-http-txt-hold01", "before", 48)), 1, 1)
		aliceLock := e.openLock(p.alice.signedIn, path)
		bobLock := e.openLock(p.bob, path)
		e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring("op-http-txt-acq001", object)),
			http.StatusOK, granted("op-http-txt-acq001", object, "alice@example.com", true))

		uses := e.callsTo("LockUse")
		expectNamedError(t, "malformed lock session", e.mutateObject(p.alice.signedIn, path, setText("op-http-txt-hold02", "pls_nope", object, "after", 60)), http.StatusBadRequest, "bad_request")
		if got := e.callsTo("LockUse"); got != uses {
			t.Fatalf("a malformed lock session reached the directory: %d -> %d", uses, got)
		}
		for name, c := range map[string]struct {
			s      signedIn
			lock   string
			status int
			code   string
		}{
			"the other participant's session": {p.bob, bobLock, http.StatusConflict, "not_lock_holder"},
			"another account's session":       {p.bob, aliceLock, http.StatusGone, "lock_session_gone"},
			"an unknown session":              {p.alice.signedIn, "pls_00000000000000000000000000000000", http.StatusGone, "lock_session_gone"},
		} {
			expectNamedError(t, name, e.mutateObject(c.s, path, setText("op-http-txt-hold03", c.lock, object, "after", 60)), c.status, c.code)
			e.expectApplies(1)
		}
		e.expectTexts(p.alice.signedIn, path, [2]any{"before", 48})

		multiline := "edited\nsecond line"
		if got := expectMutated(t, e.mutateObject(p.alice.signedIn, path, setText("op-http-txt-hold03", aliceLock, object, multiline, 200)), 2, 0); got != object {
			t.Fatalf("edited object = %s, want %s", got, object)
		}
		e.expectTexts(p.bob, path, [2]any{multiline, 200})

		// The holder edits a missing object and an object of another tenant
		// whose lease it took on its own canvas: both are the forbidden
		// answer and reveal nothing.
		bobCanvas := e.streamer(p.op, "carol1", "carol@example.com")
		foreign := expectMutated(t, e.mutateObject(bobCanvas.signedIn, bobCanvas.path, createText("op-http-txt-hold04", "carol's secret text", 48)), 1, 1)
		for i, id := range []string{"obj-missing", foreign} {
			acquire := "op-http-txt-acq00" + string(rune('2'+i))
			e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring(acquire, id)), http.StatusOK, granted(acquire, id, "alice@example.com", true))
			res := e.mutateObject(p.alice.signedIn, path, setText("op-http-txt-hold0"+string(rune('5'+i)), aliceLock, id, "overwrite", 60))
			body := e.bodies[len(e.bodies)-1]
			expectNamedError(t, id, res, http.StatusForbidden, "forbidden")
			if strings.Contains(body, "carol") || strings.Contains(body, bobCanvas.canvasID) || strings.Contains(body, id) {
				t.Fatalf("refusal reveals the object: %s", body)
			}
		}
		e.expectTexts(bobCanvas.signedIn, bobCanvas.path, [2]any{"carol's secret text", 48})

		// Ending the lock session (a disconnection) frees the lock; a late
		// edit through it is refused and the confirmed text stays.
		if res := e.endLock(p.alice.signedIn, path, aliceLock); res.StatusCode != http.StatusNoContent {
			t.Fatalf("end lock session = %d", res.StatusCode)
		}
		expectNamedError(t, "ended session", e.mutateObject(p.alice.signedIn, path, setText("op-http-txt-hold07", aliceLock, object, "late", 60)), http.StatusGone, "lock_session_gone")
		e.expectLocks(p.bob, path, lockList())
		e.expectTexts(p.bob, path, [2]any{multiline, 200})
	})
}

// S9, S10: other tenants, a revoked moderator, an inactive subscription, and
// an account without a tenant can neither read nor edit; every refusal is
// the same forbidden answer, before the body is read, and names nothing of
// the canvas or its text.
func TestObjectMutationsAreForbiddenOutsideTheCanvasMembers(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	bob := e.streamer(op, "bob001", "bob@example.com")
	carol := e.streamer(op, "carol1", "carol@example.com")
	moderatorID := e.register("op-http-txt-reg-mod001", "moderator@example.com")
	e.moderators.Store([2]string{alice.tenantID, string(moderatorID)}, true)
	moderator := e.signIn("moderator@example.com")
	e.register("op-http-txt-reg-nobody", "nobody@example.com")
	nobody := e.signIn("nobody@example.com")
	const secret = "alice's private text"
	object := expectMutated(t, e.mutateObject(moderator, alice.path, createText("op-http-txt-deny00", secret, 48)), 1, 1)
	expectMutated(t, e.mutateObject(carol.signedIn, carol.path, createText("op-http-txt-deny05", "carol", 48)), 1, 1)

	e.moderators.Delete([2]string{alice.tenantID, string(moderatorID)})
	e.subs.SetStatus(carol.tenantID, access.SubscriptionInactive)
	callers := map[string]struct {
		session signedIn
		path    string
	}{
		"revoked moderator":        {moderator, alice.path},
		"another streamer":         {bob.signedIn, alice.path},
		"operator":                 {op, alice.path},
		"account without a tenant": {nobody, alice.path},
		"inactive owner":           {carol.signedIn, carol.path},
		"other tenant, own canvas": {bob.signedIn, "/api/tenants/" + alice.tenantID + "/canvases/" + bob.canvasID},
	}
	bodies := map[string]option{
		"valid create": withBody("application/json", `{"operation_id":"op-http-txt-deny01","type":"create_text","mutation":{"content":"x","size":48,"x":0,"y":0,"width":10,"height":10}}`),
		"valid edit":   withBody("application/json", `{"operation_id":"op-http-txt-deny01","type":"set_text","mutation":{"object_id":"`+object+`","content":"x","size":48}}`),
		"invalid":      withBody("application/json", `{"operation_id":"op-http-txt-deny01","type":"create_text","mutation":{"content":"","size":1}}`),
		"malformed":    withBody("application/json", `{`),
	}
	for caller, c := range callers {
		t.Run(caller+" reads", func(t *testing.T) {
			res := e.do(http.MethodGet, c.path, nil, withSession(c.session.token))
			raw := e.bodies[len(e.bodies)-1]
			expectError(t, res, http.StatusForbidden, "forbidden")
			if strings.Contains(raw, "private") || strings.Contains(raw, alice.canvasID) {
				t.Fatalf("refusal reveals the canvas: %s", raw)
			}
		})
		for body, b := range bodies {
			t.Run(caller+", "+body, func(t *testing.T) {
				res := e.mutateObject(c.session, c.path, nil, b)
				raw := e.bodies[len(e.bodies)-1]
				expectError(t, res, http.StatusForbidden, "forbidden")
				if strings.Contains(raw, "private") || strings.Contains(raw, object) || strings.Contains(raw, alice.canvasID) {
					t.Fatalf("refusal reveals the canvas: %s", raw)
				}
				e.expectApplies(2)
			})
		}
	}
	// A canvas missing from the caller's own tenant is the same answer.
	for _, path := range []string{"/api/tenants/" + bob.tenantID + "/canvases/" + alice.canvasID, "/api/tenants/" + bob.tenantID + "/canvases/missing"} {
		res := e.mutateObject(bob.signedIn, path, createText("op-http-txt-deny04", "x", 48))
		raw := e.bodies[len(e.bodies)-1]
		expectError(t, res, http.StatusForbidden, "forbidden")
		if strings.Contains(raw, alice.canvasID) {
			t.Fatalf("refusal reveals the canvas: %s", raw)
		}
	}
	expectError(t, e.do(http.MethodPost, alice.path+"/objects/mutations", createText("op-http-txt-deny02", "x", 48)), http.StatusUnauthorized, "unauthorized")
	e.expectApplies(2)
	e.expectTexts(alice.signedIn, alice.path, [2]any{secret, 48})

	// A deactivation confirmed after the reauthorization makes the store
	// refuse: the same forbidden answer, never internal.
	e.canvases.FailNext(canvas.ErrInactive)
	expectError(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-deny03", "late", 48)), http.StatusForbidden, "forbidden")
	e.expectApplies(2)
}

// S13, CTRL-IDEM-01: a retry, also over another session, answers the same
// body with one effect; a different payload under the same operation ID is
// a conflict that changes nothing.
func TestObjectMutationReplayReturnsTheSameAnswer(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	other := e.signIn("alice@example.com")

	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-idem01", "hello\nworld", 48)), 1, 1)
	first := e.bodies[len(e.bodies)-1]
	for _, s := range []signedIn{alice.signedIn, other} {
		e.mutateObject(s, alice.path, createText("op-http-txt-idem01", "hello\nworld", 48))
		if again := e.bodies[len(e.bodies)-1]; again != first {
			t.Fatalf("replay body = %s, want %s", again, first)
		}
	}
	e.expectApplies(1)

	moved := createText("op-http-txt-idem01", "hello\nworld", 48)
	moved["mutation"].(map[string]any)["x"] = 11
	for name, body := range map[string]map[string]any{
		"other content":    createText("op-http-txt-idem01", "hello world", 48),
		"other size":       createText("op-http-txt-idem01", "hello\nworld", 49),
		"other placement":  moved,
		"other kind of op": setText("op-http-txt-idem01", "", "obj-fake-1", "hello\nworld", 48),
	} {
		t.Run(name, func(t *testing.T) {
			status, code := http.StatusConflict, "conflict"
			if body["type"] == "set_text" {
				// Without a lock the edit never reaches the store.
				code = "not_lock_holder"
			}
			expectError(t, e.mutateObject(alice.signedIn, alice.path, body), status, code)
			e.expectApplies(1)
			e.expectTexts(alice.signedIn, alice.path, [2]any{"hello\nworld", 48})
		})
	}

	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-idem02", "later", 48)), 2, 2)
	e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-idem01", "hello\nworld", 48))
	if again := e.bodies[len(e.bodies)-1]; again != first {
		t.Fatalf("replay after a later change = %s, want %s", again, first)
	}
	e.expectApplies(2)
}

// S14, CTRL-WEB-01 (TE-014 ingress): the object mutation route is a Session
// route, so Origin and the CSRF token are checked before the session is
// read, the body is decoded, the domain runs, or storage changes.
func TestObjectMutationsCheckOriginAndCSRFBeforeTheDomain(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	other := e.signIn("alice@example.com")
	body := createText("op-http-txt-web001", "hello", 48)
	path := alice.path + "/objects/mutations"

	for name, c := range map[string]struct {
		opts   []option
		reason ingress.Reason
	}{
		"missing CSRF":                 {[]option{withSession(alice.token)}, ingress.ReasonCSRF},
		"invalid CSRF":                 {[]option{withSession(alice.token), withCSRF("not-the-token")}, ingress.ReasonCSRF},
		"other session CSRF":           {[]option{withSession(alice.token), withCSRF(other.csrf)}, ingress.ReasonCSRF},
		"absent Origin":                {[]option{withSession(alice.token), withCSRF(alice.csrf), withoutOrigin()}, ingress.ReasonOrigin},
		"hostile Origin":               {[]option{withSession(alice.token), withCSRF(alice.csrf), withOrigin("https://evil.test")}, ingress.ReasonOrigin},
		"null Origin":                  {[]option{withSession(alice.token), withCSRF(alice.csrf), withOrigin("null")}, ingress.ReasonOrigin},
		"suffix Origin":                {[]option{withSession(alice.token), withCSRF(alice.csrf), withOrigin(origin + ".evil.test")}, ingress.ReasonOrigin},
		"missing CSRF, malformed body": {[]option{withSession(alice.token), withBody("application/json", "{")}, ingress.ReasonCSRF},
		"missing CSRF, invalid text":   {[]option{withSession(alice.token), withBody("application/json", `{"operation_id":"op-http-txt-web001","type":"create_text","mutation":{"content":"","size":1}}`)}, ingress.ReasonCSRF},
	} {
		before := e.effects()
		count := reasonCount(e.ingress, c.reason)
		res := e.do(http.MethodPost, path, body, c.opts...)
		if sessionCookie(res) != nil {
			t.Fatalf("%s: a refused mutation touched the session cookie", name)
		}
		expectError(t, res, http.StatusForbidden, "forbidden")
		e.expectNoEffect("object mutation with "+name, before)
		if got := reasonCount(e.ingress, c.reason); got != count+1 {
			t.Fatalf("%s: %s rejections = %d, want %d", name, c.reason, got, count+1)
		}
		if e.canvases.Correlation("op-http-txt-web001") != "" {
			t.Fatalf("%s retained the operation", name)
		}
	}
	if got := e.canvases.ApplyCalls(); got != 0 {
		t.Fatalf("Apply calls = %d, want 0", got)
	}
	e.expectTexts(alice.signedIn, alice.path)

	// Valid CSRF from the allowed Origin reaches the domain.
	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, body), 1, 1)
	e.expectApplies(1)
}

// S15: the confirmation log and the retained operation carry the request
// correlation; logs carry no text content, email, or token.
func TestObjectMutationLogsAreCorrelatedWithoutContent(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	const decoy = "decoy-text-content-41f7"

	res := e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-log001", decoy, 48))
	correlationID := res.Header.Get(httpx.CorrelationHeader)
	object := expectMutated(t, res, 1, 1)
	if got := e.canvases.Correlation("op-http-txt-log001"); got == "" || got != correlationID {
		t.Fatalf("retained correlation %q, response %q", got, correlationID)
	}
	e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-log001", decoy+" changed", 48))
	e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-log002", decoy, 7))
	e.mutateObject(alice.signedIn, alice.path, setText("op-http-txt-log003", "", object, decoy, 48))

	logs := e.logs.String()
	var confirmed []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, `"msg":"canvas object mutation confirmed"`) {
			confirmed = append(confirmed, line)
		}
	}
	if len(confirmed) != 1 {
		t.Fatalf("confirmation logs = %q, want one", confirmed)
	}
	for _, want := range []string{
		`"correlation_id":"` + correlationID + `"`,
		`"tenant_id":"` + alice.tenantID + `"`,
		`"canvas_id":"` + alice.canvasID + `"`,
		`"type":"create_text"`,
		`"object_id":"` + object + `"`,
		`"revision":1`,
	} {
		if !strings.Contains(confirmed[0], want) {
			t.Fatalf("confirmation log %q lacks %s", confirmed[0], want)
		}
	}
	for name, s := range map[string]string{
		"text content":  decoy,
		"email":         "alice@example.com",
		"session token": alice.token,
		"CSRF token":    alice.csrf,
	} {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain the %s", name)
		}
	}
}

// S17 (own part), S18: a storage failure answers internal without its cause
// and changes nothing; a retry under the same operation ID then commits.
func TestObjectMutationStoreFailureChangesNothing(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")

	e.canvases.FailNext(errors.New("database unavailable: decoy-db-detail"))
	res := e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-fail01", "hello", 48))
	raw := e.bodies[len(e.bodies)-1]
	expectError(t, res, http.StatusInternalServerError, "internal")
	if strings.Contains(raw, "decoy") || strings.Contains(raw, "database") {
		t.Fatalf("internal answer leaks its cause: %s", raw)
	}
	e.expectApplies(0)
	e.expectTexts(alice.signedIn, alice.path)

	expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-txt-fail01", "hello", 48)), 1, 1)
	e.expectTexts(alice.signedIn, alice.path, [2]any{"hello", 48})
}

// The snapshot names the size of text objects only; every other kind has
// no size field.
func TestSnapshotCarriesSizeOnlyOnTextObjects(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-txt-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	e.canvases.byID[alice.key()] = canvas.Canvas{Key: alice.key(), Dimensions: canvas.DefaultDimensions, Revision: 2, Objects: []canvas.Object{
		{ID: "obj-text", Kind: canvas.KindText, Content: "a\nb", TextSize: 64, Transform: canvas.Transform{Width: 10, Height: 10}, Z: 1},
		{ID: "obj-image", Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 10, Height: 10}, Z: 2},
	}}

	res := e.do(http.MethodGet, alice.path, nil, withSession(alice.token))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d", res.StatusCode)
	}
	var body struct {
		Objects []json.RawMessage `json:"objects"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"id":"obj-text","kind":"text","content":"a\nb","size":64,"x":0,"y":0,"width":10,"height":10,"rotation":0,"z":1}`,
		`{"id":"obj-image","kind":"image","content":"ref-1","x":0,"y":0,"width":10,"height":10,"rotation":0,"z":2}`,
	}
	if len(body.Objects) != len(want) {
		t.Fatalf("objects = %s", body.Objects)
	}
	for i, o := range body.Objects {
		if string(o) != want[i] {
			t.Fatalf("object %d = %s, want %s", i, o, want[i])
		}
	}
}
