package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/enzoruiz/pepicanvas/backend/internal/access"
	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/locking"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
)

// objectMutationDecoder decodes the mutation field of an object mutation
// request into its domain mutation. Unknown fields and missing required
// fields are errors; the domain rules run after, in canvas.Validate.
type objectMutationDecoder func(raw json.RawMessage) (canvas.Mutation, error)

// objectMutations maps each object mutation type to its decoder. A story
// adds its mutation with one entry and its decoder, and the route, its
// authorization, the lock gate, and the error answers stay as they are:
// US-009 registers "set_transform", decoding {object_id, x, y, width,
// height, rotation} into canvas.SetTransform, and US-010 registers
// "delete_object" decoding {object_id} into canvas.DeleteObject.
// locking.ApplyLocked requires the object's lease for both.
var objectMutations = map[string]objectMutationDecoder{
	"create_text":   decodeCreateText,
	"set_text":      decodeSetText,
	"set_transform": decodeSetTransform,
	// US-010: deleting needs the object's lease.
	"delete_object": decodeDeleteObject,
}

// objectMutationBody is the envelope of every object mutation. The mutation
// stays raw until its type selects the decoder.
type objectMutationBody struct {
	OperationID string `json:"operation_id"`
	// LockSessionID is the lock session holding the object's lease, needed
	// by the protected mutations.
	LockSessionID *string         `json:"lock_session_id"`
	Type          string          `json:"type"`
	Mutation      json.RawMessage `json:"mutation"`
}

// createTextBody decodes required values as pointers, so a missing or null
// value is rejected rather than read as zero. Rotation defaults to 0.
type createTextBody struct {
	Content  *string  `json:"content"`
	Size     *int     `json:"size"`
	X        *int     `json:"x"`
	Y        *int     `json:"y"`
	Width    *int     `json:"width"`
	Height   *int     `json:"height"`
	Rotation *float64 `json:"rotation"`
}

type setTextBody struct {
	ObjectID *string `json:"object_id"`
	Content  *string `json:"content"`
	Size     *int    `json:"size"`
}

// setTransformBody places an object; every field is required, so a client
// always sends the whole placement it confirmed.
type setTransformBody struct {
	ObjectID *string  `json:"object_id"`
	X        *int     `json:"x"`
	Y        *int     `json:"y"`
	Width    *int     `json:"width"`
	Height   *int     `json:"height"`
	Rotation *float64 `json:"rotation"`
}

type objectMutationResult struct {
	Revision int64  `json:"revision"`
	ObjectID string `json:"object_id"`
	Z        int64  `json:"z"`
}

var errMissingFields = errors.New("mutation fields are missing")

func decodeCreateText(raw json.RawMessage) (canvas.Mutation, error) {
	var body createTextBody
	if err := decodeMutation(raw, &body); err != nil {
		return nil, err
	}
	if body.Content == nil || body.Size == nil || body.X == nil || body.Y == nil || body.Width == nil || body.Height == nil {
		return nil, errMissingFields
	}
	var rotation float64
	if body.Rotation != nil {
		rotation = *body.Rotation
	}
	return canvas.CreateObject{
		Kind:      canvas.KindText,
		Content:   *body.Content,
		TextSize:  *body.Size,
		Transform: canvas.Transform{X: *body.X, Y: *body.Y, Width: *body.Width, Height: *body.Height, Rotation: rotation},
	}, nil
}

func decodeSetText(raw json.RawMessage) (canvas.Mutation, error) {
	var body setTextBody
	if err := decodeMutation(raw, &body); err != nil {
		return nil, err
	}
	if body.ObjectID == nil || body.Content == nil || body.Size == nil {
		return nil, errMissingFields
	}
	return canvas.SetText{ObjectID: *body.ObjectID, Content: *body.Content, Size: *body.Size}, nil
}

// decodeSetTransform decodes a move, resize, or rotation (US-009). The store
// puts the object on top and refuses a size that stretches an image or
// video.
func decodeSetTransform(raw json.RawMessage) (canvas.Mutation, error) {
	var body setTransformBody
	if err := decodeMutation(raw, &body); err != nil {
		return nil, err
	}
	if body.ObjectID == nil || body.X == nil || body.Y == nil || body.Width == nil || body.Height == nil || body.Rotation == nil {
		return nil, errMissingFields
	}
	return canvas.SetTransform{
		ObjectID:  *body.ObjectID,
		Transform: canvas.Transform{X: *body.X, Y: *body.Y, Width: *body.Width, Height: *body.Height, Rotation: *body.Rotation},
	}, nil
}

type deleteObjectBody struct {
	ObjectID *string `json:"object_id"`
}

// decodeDeleteObject decodes {object_id} into canvas.DeleteObject (US-010).
// Deleting is permanent: there is no restore mutation.
func decodeDeleteObject(raw json.RawMessage) (canvas.Mutation, error) {
	var body deleteObjectBody
	if err := decodeMutation(raw, &body); err != nil {
		return nil, err
	}
	if body.ObjectID == nil {
		return nil, errMissingFields
	}
	return canvas.DeleteObject{ObjectID: *body.ObjectID}, nil
}

// decodeMutation decodes one JSON object into into with the rules of
// decodeJSON; the envelope already bounded its size.
func decodeMutation(raw json.RawMessage, into any) error {
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("mutation must be an object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return errors.New("malformed mutation")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after mutation")
	}
	return nil
}

// mutateObject applies one object mutation to the canvas of the path (S19).
// The ingress checks Origin and the CSRF token before the session is read,
// and the session and the edit access (owner or moderator) are checked
// before the body is read, so every other caller gets the same answer
// whatever it sends. The mutation is validated before any lock session is
// looked up or the store is called, the caller is reauthorized immediately
// before the commit, and the commit runs through locking.ApplyLocked: a
// protected mutation commits only inside the lock session holding the
// object's lease. A retry under the same operation ID returns the same
// answer without a second effect.
func (a *api) mutateObject(w http.ResponseWriter, r *http.Request) {
	_, principal, ok := a.authenticate(w, r)
	if !ok {
		return
	}
	key, ok := a.authorizeCanvas(w, r, principal, access.ActionEdit)
	if !ok {
		return
	}
	var body objectMutationBody
	if err := decodeJSON(w, r, &body); err != nil {
		a.responder.Error(w, r, httpx.ErrBadRequest, err)
		return
	}
	decode, ok := objectMutations[body.Type]
	if !ok {
		a.responder.Error(w, r, httpx.ErrBadRequest, errors.New("unknown object mutation type"))
		return
	}
	mutation, err := decode(body.Mutation)
	if err != nil {
		a.responder.Error(w, r, httpx.ErrBadRequest, fmt.Errorf("%s: %w", body.Type, err))
		return
	}
	correlationID, _ := correlation.FromContext(r.Context())
	operation := canvas.Operation{ID: body.OperationID, CorrelationID: correlationID.String()}
	if err := canvas.Validate(key, operation, mutation); err != nil {
		a.responder.Error(w, r, httpx.ErrBadRequest, err)
		return
	}
	var id string
	if body.LockSessionID != nil {
		id = *body.LockSessionID
		if a.Locks == nil {
			a.responder.Error(w, r, httpx.ErrLockUnavailable, errLocksUnavailable)
			return
		}
		if !lockSessionID.MatchString(id) {
			a.responder.Error(w, r, httpx.ErrBadRequest, errors.New("malformed lock session ID"))
			return
		}
	}

	var (
		result  canvas.Result
		loadErr error
	)
	commit := func(session *locking.Session) error {
		var err error
		result, err = locking.ApplyLocked(r.Context(), session, a.Canvases, key, operation, mutation)
		return err
	}
	err = access.GuardMutation(func() (access.Request, error) {
		membership, found, err := a.Memberships.MembershipOf(r.Context(), principal.AccountID, key.TenantID)
		loadErr = err
		return access.CanvasRequest(membership, found, key.TenantID, access.ActionEdit), err
	}, func() error {
		if body.LockSessionID == nil {
			return commit(nil)
		}
		return a.Locks.Directory.Use(r.Context(), id, key.TenantID, string(principal.AccountID), commit)
	})
	switch {
	case loadErr != nil:
		a.responder.Error(w, r, httpx.ErrInternal, loadErr)
	case err == nil:
		a.Logger.InfoContext(r.Context(), "canvas object mutation confirmed",
			slog.String("tenant_id", key.TenantID),
			slog.String("canvas_id", key.CanvasID),
			slog.String("type", body.Type),
			slog.String("object_id", result.ObjectID),
			slog.Int64("revision", result.Revision),
		)
		writeJSON(w, http.StatusOK, objectMutationResult{Revision: result.Revision, ObjectID: result.ObjectID, Z: result.Z})
	case errors.Is(err, canvas.ErrNotFound), errors.Is(err, canvas.ErrInactive):
		// A missing canvas or object, also one of another tenant, and a
		// deactivation confirmed after the reauthorization are the route's
		// access denial; the answer names nothing of them.
		a.responder.Error(w, r, httpx.ErrForbidden, access.ErrAccessDenied)
	case errors.Is(err, canvas.ErrOperationConflict):
		a.responder.Error(w, r, httpx.ErrConflict, err)
	case errors.Is(err, canvas.ErrInvalid):
		a.responder.Error(w, r, httpx.ErrBadRequest, err)
	default:
		// A denial ends the lock session before answering, as on the lock
		// routes; not holding the lease and an ended session have their
		// lock answers.
		a.lockError(w, r, principal, key, id, err)
	}
}
