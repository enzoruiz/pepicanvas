package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/ingress"
)

// deleteObject is a delete_object request under the lock session lock; an
// empty lock leaves lock_session_id out.
func deleteObject(op, lock, object string) map[string]any {
	body := map[string]any{
		"operation_id": op,
		"type":         "delete_object",
		"mutation":     map[string]any{"object_id": object},
	}
	if lock != "" {
		body["lock_session_id"] = lock
	}
	return body
}

// US-010 S4, S7, S9, S12: deleting needs the lock: without a lock session or
// through a session without the lease nothing is deleted. Cancelling keeps
// the object and frees the lock at once for another participant. The holder
// deletes; the object leaves every snapshot, and any later command on it,
// also a second delete under the lease, is the forbidden answer, which names
// nothing of the object. A retry of the delete answers the same body.
func TestDeleteObjectCommitsOnlyForTheLockHolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		path := p.alice.path
		kept := expectMutated(t, e.mutateObject(p.alice.signedIn, path, createText("op-http-del-seed01", "kept", 48)), 1, 1)
		gone := expectMutated(t, e.mutateObject(p.alice.signedIn, path, createText("op-http-del-seed02", "gone", 48)), 2, 2)

		expectNamedError(t, "no lock", e.mutateObject(p.alice.signedIn, path, deleteObject("op-http-del-001", "", gone)), http.StatusConflict, "not_lock_holder")
		aliceLock := e.openLock(p.alice.signedIn, path)
		bobLock := e.openLock(p.bob, path)
		e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring("op-http-del-acq01", gone)),
			http.StatusOK, granted("op-http-del-acq01", gone, "alice@example.com", true))
		expectNamedError(t, "session without the lease", e.mutateObject(p.bob, path, deleteObject("op-http-del-001", bobLock, gone)), http.StatusConflict, "not_lock_holder")
		e.expectApplies(2)

		// Cancel before confirming: the object stays and its lock is free.
		e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring("op-http-del-acq02", kept)),
			http.StatusOK, granted("op-http-del-acq02", kept, "alice@example.com", true))
		e.expectBody(e.lockAction(p.alice.signedIn, path, aliceLock, "release", releasing("op-http-del-rel01", kept, "cancelled")),
			http.StatusOK, released("op-http-del-rel01", kept, "cancelled"))
		e.expectLocks(p.bob, path, lockList(lockOf(gone, "alice@example.com", false)))
		e.expectBody(e.lockAction(p.bob, path, bobLock, "acquire", acquiring("op-http-del-acq03", kept)),
			http.StatusOK, granted("op-http-del-acq03", kept, "bob@example.com", true))
		e.expectTexts(p.bob, path, [2]any{"kept", 48}, [2]any{"gone", 48})

		if got := expectMutated(t, e.mutateObject(p.alice.signedIn, path, deleteObject("op-http-del-001", aliceLock, gone)), 3, 0); got != gone {
			t.Fatalf("deleted object = %s, want %s", got, gone)
		}
		deleted := e.bodies[len(e.bodies)-1]
		e.expectTexts(p.bob, path, [2]any{"kept", 48})
		e.mutateObject(p.alice.signedIn, path, deleteObject("op-http-del-001", aliceLock, gone))
		if again := e.bodies[len(e.bodies)-1]; again != deleted {
			t.Fatalf("replayed delete = %s, want %s", again, deleted)
		}

		for name, body := range map[string]map[string]any{
			"edit after the delete":   setText("op-http-del-002", aliceLock, gone, "back", 48),
			"second delete":           deleteObject("op-http-del-003", aliceLock, gone),
			"delete of a missing one": deleteObject("op-http-del-004", aliceLock, "obj-missing"),
		} {
			if strings.Contains(name, "missing") {
				e.lockAction(p.alice.signedIn, path, aliceLock, "acquire", acquiring("op-http-del-acq04", "obj-missing"))
			}
			res := e.mutateObject(p.alice.signedIn, path, body)
			raw := e.bodies[len(e.bodies)-1]
			expectNamedError(t, name, res, http.StatusForbidden, "forbidden")
			if strings.Contains(raw, gone) || strings.Contains(raw, "obj-missing") || strings.Contains(raw, "gone") {
				t.Fatalf("%s: refusal names the object: %s", name, raw)
			}
		}
		e.expectApplies(3)
		e.expectTexts(p.alice.signedIn, path, [2]any{"kept", 48})
	})
}

// US-010 S4: the delete_object mutation is decoded strictly: a missing,
// null, or malformed object ID and unknown fields are a bad request that
// never reaches the store.
func TestDeleteObjectRejectsMalformedMutations(t *testing.T) {
	e := newEnv(t, httpapi.DefaultLimits)
	op := e.operator("op-http-del-oper01", "operator@example.com")
	alice := e.streamer(op, "alice1", "alice@example.com")
	object := expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-del-seed01", "kept", 48)), 1, 1)
	for name, mutation := range map[string]any{
		"missing object":  map[string]any{},
		"null object":     map[string]any{"object_id": nil},
		"empty object":    map[string]any{"object_id": ""},
		"spaced object":   map[string]any{"object_id": "obj fake"},
		"numeric object":  map[string]any{"object_id": 7},
		"unknown field":   map[string]any{"object_id": object, "restore": true},
		"not an object":   []string{object},
		"missing payload": nil,
	} {
		t.Run(name, func(t *testing.T) {
			body := map[string]any{"operation_id": "op-http-del-bad1", "type": "delete_object", "mutation": mutation}
			expectError(t, e.mutateObject(alice.signedIn, alice.path, body), http.StatusBadRequest, "bad_request")
			if got := e.canvases.ApplyCalls(); got != 1 {
				t.Fatalf("Apply calls = %d, want 1", got)
			}
			e.expectTexts(alice.signedIn, alice.path, [2]any{"kept", 48})
		})
	}
}

// US-010 S17 (CTRL-WEB-01): a delete is refused for a missing, invalid, or
// other session's CSRF token and an absent or hostile Origin before the
// session, the lock directory, or the store is reached; the valid token from
// the allowed Origin reaches the lock check.
func TestDeleteObjectChecksOriginAndCSRFBeforeTheDomain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := newLockEnv(t, lockOptions{})
		p := e.lockParticipants()
		alice := p.alice
		other := e.signIn("alice@example.com")
		object := expectMutated(t, e.mutateObject(alice.signedIn, alice.path, createText("op-http-del-seed01", "kept", 48)), 1, 1)
		lock := e.openLock(alice.signedIn, alice.path)
		e.lockAction(alice.signedIn, alice.path, lock, "acquire", acquiring("op-http-del-acq01", object))
		body := deleteObject("op-http-del-web1", lock, object)
		calls := e.canvases.ApplyCalls()
		uses := e.callsTo("LockUse")
		for name, c := range map[string]struct {
			opts   []option
			reason ingress.Reason
		}{
			"missing CSRF":       {[]option{withSession(alice.token)}, ingress.ReasonCSRF},
			"invalid CSRF":       {[]option{withSession(alice.token), withCSRF("not-the-token")}, ingress.ReasonCSRF},
			"other session CSRF": {[]option{withSession(alice.token), withCSRF(other.csrf)}, ingress.ReasonCSRF},
			"absent Origin":      {[]option{withSession(alice.token), withCSRF(alice.csrf), withoutOrigin()}, ingress.ReasonOrigin},
			"hostile Origin":     {[]option{withSession(alice.token), withCSRF(alice.csrf), withOrigin("https://evil.test")}, ingress.ReasonOrigin},
		} {
			count := reasonCount(e.ingress, c.reason)
			expectNamedError(t, name, e.do(http.MethodPost, alice.path+"/objects/mutations", body, c.opts...), http.StatusForbidden, "forbidden")
			if got := reasonCount(e.ingress, c.reason); got != count+1 {
				t.Fatalf("%s: %s rejections = %d, want %d", name, c.reason, got, count+1)
			}
			if e.canvases.ApplyCalls() != calls || e.callsTo("LockUse") != uses {
				t.Fatalf("%s reached the domain", name)
			}
		}
		e.expectTexts(alice.signedIn, alice.path, [2]any{"kept", 48})
		expectMutated(t, e.mutateObject(alice.signedIn, alice.path, body), 2, 0)
		e.expectTexts(alice.signedIn, alice.path)
	})
}
