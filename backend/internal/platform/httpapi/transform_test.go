package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/ingress"
)

// place is the mutation body of a set_transform.
type place struct {
	x, y, width, height int
	rotation            float64
}

// setTransform is a set_transform request under the lock session lock; an
// empty lock leaves lock_session_id out.
func setTransform(op, lock, object string, p place) map[string]any {
	body := map[string]any{
		"operation_id": op,
		"type":         "set_transform",
		"mutation": map[string]any{
			"object_id": object, "x": p.x, "y": p.y, "width": p.width, "height": p.height, "rotation": p.rotation,
		},
	}
	if lock != "" {
		body["lock_session_id"] = lock
	}
	return body
}

// expectPlaced checks the snapshot at path lists the objects in ids, bottom
// first, and that the object moved sits at p.
func (e *env) expectPlaced(s signedIn, path string, ids []string, moved string, p place) {
	e.t.Helper()
	objects := e.snapshotObjects(s, path)
	if len(objects) != len(ids) {
		e.t.Fatalf("objects = %v, want %v", objects, ids)
	}
	for i, o := range objects {
		if o["id"] != ids[i] {
			e.t.Fatalf("object %d = %v, want %s (order %v)", i, o, ids[i], ids)
		}
		if o["id"] == moved && (o["x"] != float64(p.x) || o["y"] != float64(p.y) || o["width"] != float64(p.width) || o["height"] != float64(p.height) || o["rotation"] != p.rotation) {
			e.t.Fatalf("moved object = %v, want %+v", o, p)
		}
	}
}

// US-009 S4-S7, D2: a transform needs the lock session holding the object's
// lease; without it, or through another participant's session, it is
// refused before the store and the order stays. The holder's transform
// moves, resizes, and rotates the object and puts it on top.
func TestSetTransformCommitsOnlyForTheLockHolderAndGoesOnTop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		path := p.alice.path
		first := expectMutated(t, e.mutateObject(p.alice.signedIn, path, createText("op-http-tf-make01", "first", 48)), 1, 1)
		second := expectMutated(t, e.mutateObject(p.bob, path, createText("op-http-tf-make02", "second", 48)), 2, 2)
		aliceLock := e.openLock(p.alice.signedIn, path)
		bobLock := e.openLock(p.bob, path)
		e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring("op-http-tf-acq001", first)),
			http.StatusOK, granted("op-http-tf-acq001", first, "alice@example.com", true))
		moved := place{x: -40, y: 70, width: 64, height: 480, rotation: 12.5}
		calls := e.canvases.ApplyCalls()

		for name, c := range map[string]struct {
			s      signedIn
			lock   string
			status int
			code   string
		}{
			"no lock session":                 {p.alice.signedIn, "", http.StatusConflict, "not_lock_holder"},
			"the other participant's session": {p.bob, bobLock, http.StatusConflict, "not_lock_holder"},
		} {
			expectNamedError(t, name, e.mutateObject(c.s, path, setTransform("op-http-tf-move01", c.lock, first, moved)), c.status, c.code)
		}
		if got := e.canvases.ApplyCalls(); got != calls {
			t.Fatalf("refused transforms reached the store: %d -> %d calls", calls, got)
		}
		e.expectApplies(2)
		e.expectPlaced(p.alice.signedIn, path, []string{first, second}, "", place{})

		if got := expectMutated(t, e.mutateObject(p.alice.signedIn, path, setTransform("op-http-tf-move01", aliceLock, first, moved)), 3, 3); got != first {
			t.Fatalf("moved object = %s, want %s", got, first)
		}
		e.expectPlaced(p.bob, path, []string{second, first}, first, moved)
	})
}

// US-009 D2: every field of a set_transform is required and the domain
// rules apply; a malformed or invalid transform is a bad request that never
// reaches the lock directory or the store.
func TestSetTransformRejectsMalformedAndInvalidBodies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		path := p.alice.path
		object := expectMutated(t, e.mutateObject(p.alice.signedIn, path, createText("op-http-tf-bad000", "kept", 48)), 1, 1)
		lock := e.openLock(p.alice.signedIn, path)
		e.lockAction(p.alice.signedIn, path, lock, "acquire", acquiring("op-http-tf-acq001", object))
		valid := place{x: 1, y: 2, width: 30, height: 40, rotation: 90}
		uses, calls := e.callsTo("LockUse"), e.canvases.ApplyCalls()

		cases := map[string]map[string]any{}
		for _, field := range []string{"object_id", "x", "y", "width", "height", "rotation"} {
			body := setTransform("op-http-tf-bad001", lock, object, valid)
			delete(body["mutation"].(map[string]any), field)
			cases["missing "+field] = body
			body = setTransform("op-http-tf-bad001", lock, object, valid)
			body["mutation"].(map[string]any)[field] = nil
			cases["null "+field] = body
		}
		extra := setTransform("op-http-tf-bad001", lock, object, valid)
		extra["mutation"].(map[string]any)["z"] = 99
		cases["unknown field z"] = extra
		text := setTransform("op-http-tf-bad001", lock, object, valid)
		text["mutation"].(map[string]any)["width"] = "30"
		cases["string width"] = text
		fraction := setTransform("op-http-tf-bad001", lock, object, valid)
		fraction["mutation"].(map[string]any)["x"] = 1.5
		cases["fractional x"] = fraction
		for name, p := range map[string]place{
			"rotation 360":      {width: 1, height: 1, rotation: 360},
			"negative rotation": {width: 1, height: 1, rotation: -0.5},
			"width 0":           {width: 0, height: 1},
			"height 32769":      {width: 1, height: canvas.MaxObjectSize + 1},
			"x beyond 32768":    {x: canvas.MaxCoordinate + 1, width: 1, height: 1},
		} {
			cases[name] = setTransform("op-http-tf-bad001", lock, object, p)
		}
		for name, body := range cases {
			expectNamedError(t, name, e.mutateObject(p.alice.signedIn, path, body), http.StatusBadRequest, "bad_request")
		}
		if got := e.callsTo("LockUse"); got != uses {
			t.Fatalf("invalid transforms reached the lock directory: %d -> %d", uses, got)
		}
		if got := e.canvases.ApplyCalls(); got != calls {
			t.Fatalf("invalid transforms reached the store: %d -> %d", calls, got)
		}
		e.expectApplies(1)
		expectMutated(t, e.mutateObject(p.alice.signedIn, path, setTransform("op-http-tf-bad001", lock, object, valid)), 2, 2)
	})
}

// US-009 S8 over the route: the store refuses a transform that stretches an
// image as a bad request, without effect.
func TestSetTransformThatBreaksTheAspectIsABadRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		path := p.alice.path
		key := canvas.Key{TenantID: p.alice.tenantID, CanvasID: p.alice.canvasID}
		e.canvases.byID[key] = canvas.Canvas{Key: key, Dimensions: canvas.DefaultDimensions, Revision: 1, Objects: []canvas.Object{
			{ID: "obj-image", Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}, Z: 1},
		}}
		lock := e.openLock(p.alice.signedIn, path)
		e.lockAction(p.alice.signedIn, path, lock, "acquire", acquiring("op-http-tf-acq001", "obj-image"))

		expectError(t, e.mutateObject(p.alice.signedIn, path, setTransform("op-http-tf-asp001", lock, "obj-image", place{width: 100, height: 100})), http.StatusBadRequest, "bad_request")
		e.expectApplies(0)
		kept := place{x: 5, y: 6, width: 100, height: 56, rotation: 45}
		expectMutated(t, e.mutateObject(p.alice.signedIn, path, setTransform("op-http-tf-asp002", lock, "obj-image", kept)), 2, 2)
		e.expectPlaced(p.alice.signedIn, path, []string{"obj-image"}, "obj-image", kept)
	})
}

// US-009 S15, CTRL-WEB-01: a set_transform is refused by the ingress for a
// missing or invalid CSRF token and an absent or hostile Origin before the
// session, the lock directory, or the store; a valid request commits.
func TestSetTransformChecksOriginAndCSRFBeforeTheDomain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		alice := p.alice
		object := expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-tf-web000", "kept", 48)), 1, 1)
		lock := e.openLock(alice.signedIn, alice.path)
		e.lockAction(alice.signedIn, alice.path, lock, "acquire", acquiring("op-http-tf-acq001", object))
		body := setTransform("op-http-tf-web001", lock, object, place{width: 10, height: 10})
		route := alice.path + "/objects/mutations"
		uses, calls := e.callsTo("LockUse"), e.canvases.ApplyCalls()

		for name, c := range map[string]struct {
			opts   []option
			reason ingress.Reason
		}{
			"missing CSRF":   {[]option{withSession(alice.token)}, ingress.ReasonCSRF},
			"invalid CSRF":   {[]option{withSession(alice.token), withCSRF("not-the-token")}, ingress.ReasonCSRF},
			"absent Origin":  {[]option{withSession(alice.token), withCSRF(alice.csrf), withoutOrigin()}, ingress.ReasonOrigin},
			"hostile Origin": {[]option{withSession(alice.token), withCSRF(alice.csrf), withOrigin("https://evil.test")}, ingress.ReasonOrigin},
		} {
			before := e.effects()
			count := reasonCount(e.ingress, c.reason)
			expectNamedError(t, name, e.do(http.MethodPost, route, body, c.opts...), http.StatusForbidden, "forbidden")
			e.expectNoEffect("set_transform with "+name, before)
			if got := reasonCount(e.ingress, c.reason); got != count+1 {
				t.Fatalf("%s: %s rejections = %d, want %d", name, c.reason, got, count+1)
			}
		}
		if e.callsTo("LockUse") != uses || e.canvases.ApplyCalls() != calls {
			t.Fatal("a refused transform reached the lock directory or the store")
		}
		e.expectApplies(1)
		expectMutated(t, e.mutateObject(alice.signedIn, alice.path, body), 2, 2)
	})
}

// US-009 D2: the snapshot names the aspect of image and video objects only.
func TestSnapshotCarriesAspectOnlyOnImageAndVideoObjects(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-tf-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	box := canvas.Transform{Width: 16, Height: 9}
	e.canvases.byID[alice.key()] = canvas.Canvas{Key: alice.key(), Dimensions: canvas.DefaultDimensions, Revision: 4, Objects: []canvas.Object{
		{ID: "obj-text", Kind: canvas.KindText, Content: "a", TextSize: 48, Transform: box, Z: 1},
		{ID: "obj-image", Kind: canvas.KindImage, Content: "ref-1", Transform: box, Aspect: canvas.Aspect{Width: 1920, Height: 1080}, Z: 2},
		{ID: "obj-video", Kind: canvas.KindVideo, Content: "ref-2", Transform: box, Aspect: canvas.Aspect{Width: 16, Height: 9}, Z: 3},
		{ID: "obj-audio", Kind: canvas.KindAudio, Content: "ref-3", Transform: box, Z: 4},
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
		`{"id":"obj-text","kind":"text","content":"a","size":48,"x":0,"y":0,"width":16,"height":9,"rotation":0,"z":1}`,
		`{"id":"obj-image","kind":"image","content":"ref-1","x":0,"y":0,"width":16,"height":9,"rotation":0,"aspect":{"width":1920,"height":1080},"z":2}`,
		`{"id":"obj-video","kind":"video","content":"ref-2","x":0,"y":0,"width":16,"height":9,"rotation":0,"aspect":{"width":16,"height":9},"z":3}`,
		`{"id":"obj-audio","kind":"audio","content":"ref-3","x":0,"y":0,"width":16,"height":9,"rotation":0,"z":4}`,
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
