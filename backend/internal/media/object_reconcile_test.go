package media_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
)

// crash stops an upload at one transition, as a process crash would: the
// upload returns nothing and runs no cleanup.
type crash string

// crashingStore crashes before or after the store applies a matching command.
type crashingStore struct {
	media.Store
	before, after func(media.Command) bool
}

func (s *crashingStore) Apply(ctx context.Context, key media.CanvasKey, operation media.Operation, command media.Command) (media.Result, error) {
	if s.before != nil && s.before(command) {
		panic(crash(fmt.Sprintf("before %T committed", command)))
	}
	result, err := s.Store.Apply(ctx, key, operation, command)
	if err == nil && s.after != nil && s.after(command) {
		panic(crash(fmt.Sprintf("after %T committed", command)))
	}
	return result, err
}

// crashingStorage crashes right after Put stored the bytes.
type crashingStorage struct {
	*fakeStorage
	afterPut bool
}

func (s *crashingStorage) Put(ctx context.Context, key string, owner media.Owner, body io.Reader, size int64) error {
	err := s.fakeStorage.Put(ctx, key, owner, body, size)
	if err == nil && s.afterPut {
		panic(crash("after Put"))
	}
	return err
}

func wantCrash(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		switch r := recover().(type) {
		case crash:
		case nil:
			t.Fatal("the upload finished; want a crash")
		default:
			panic(r)
		}
	}()
	f()
}

func isCommand[C media.Command](command media.Command) bool {
	_, ok := command.(C)
	return ok
}

// objectUpload is a kind of upload that creates its canvas object: how it
// inspects, how it is rejected, what it declares, and the object it creates.
type objectUpload struct {
	kind       media.Kind
	declared   string
	inspect    func(context.Context, []byte) (media.Inspection, error)
	reject     func(context.Context, []byte) (media.Inspection, error)
	objectKind canvas.Kind
	placed     canvas.Transform
	// aspect is the aspect the object keeps (US-009): the natural size of a
	// video, none for an audio control.
	aspect canvas.Aspect
}

// US-012 S7, S9, S13 (CTRL-S3-01): a video upload interrupted at each
// PostgreSQL and storage transition converges under reconciliation. Before
// the completion commits, nothing is served and no object exists; once the
// reservation expires, the asset is purged, its bytes are deleted exactly
// once, the quota is released, and the canvas stays without an object. A
// rejected video's abandon is purged at once. After the completion commits,
// the asset and its video object are kept and served, and a reconnecting
// retry receives the same confirmed result; after a cleanup, a reconnecting
// retry, no longer retained, is a new upload that succeeds once.
func TestReconcilerConvergesAfterEveryVideoUploadInterruption(t *testing.T) {
	reconcileObjectUploadInterruptions(t, objectUpload{
		kind: media.KindVideo, declared: "video/mp4",
		inspect: func(_ context.Context, data []byte) (media.Inspection, error) { return videoOf(data, 1080, 1920), nil },
		reject: func(_ context.Context, data []byte) (media.Inspection, error) {
			return videoOf(data, 0, 0), nil
		},
		objectKind: canvas.KindVideo, placed: canvas.Transform{X: 656, Width: 608, Height: 1080},
		aspect: canvas.Aspect{Width: 1080, Height: 1920},
	})
}

// US-014 S7, S9, S13 (CTRL-S3-01), S14: an audio upload interrupted at each
// transition converges the same way, around its audio control.
func TestReconcilerConvergesAfterEveryAudioUploadInterruption(t *testing.T) {
	reconcileObjectUploadInterruptions(t, objectUpload{
		kind: media.KindAudio, declared: "audio/wav",
		inspect: func(_ context.Context, data []byte) (media.Inspection, error) { return audioOf(data, "audio/wav"), nil },
		reject: func(context.Context, []byte) (media.Inspection, error) {
			return media.Inspection{}, media.Reject(media.RejectionDecodeFailed)
		},
		objectKind: canvas.KindAudio, placed: canvas.Transform{Width: 1, Height: 1},
	})
}

func reconcileObjectUploadInterruptions(t *testing.T, upload objectUpload) {
	ctx := context.Background()
	valid := upload.inspect
	placed := upload.placed
	natural := upload.aspect

	for _, tc := range []struct {
		name          string
		inspect       func(context.Context, []byte) (media.Inspection, error)
		store         crashingStore
		afterPut      bool
		stored        bool // the bytes reached storage before the crash
		committed     bool // the completion committed before the crash
		quarantined   bool // an abandon committed before the crash
		pendingBefore int64
	}{
		{name: "after the reservation commits", inspect: valid, store: crashingStore{after: isCommand[media.Reserve]}, pendingBefore: 1},
		{name: "after the bytes are stored", inspect: valid, afterPut: true, stored: true, pendingBefore: 1},
		{name: "before the completion commits", inspect: valid, store: crashingStore{before: isCommand[media.Complete]}, stored: true, pendingBefore: 1},
		{name: "after the completion commits", inspect: valid, store: crashingStore{after: isCommand[media.Complete]}, stored: true, committed: true},
		{name: "after a rejected upload's abandon commits", inspect: upload.reject, store: crashingStore{after: isCommand[media.Abandon]}, stored: true, quarantined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each case has its own database: the reconciler scans every canvas.
			clock := newTestClock()
			f := startServer(t, postgres.WithMediaClock(clock.Now)).fixture(t)
			f.storage.now = clock.Now
			f.inspector.set(tc.inspect)
			store := tc.store
			store.Store = f.store
			storage := &crashingStorage{fakeStorage: f.storage, afterPut: tc.afterPut}
			crashing := media.NewUploads(&store, storage, f.inspector)
			req := f.request("hello", "ref-1")
			req.DeclaredType = upload.declared
			wantCrash(t, func() { _, _ = crashing.Upload(ctx, req) })
			reserved := f.reservation(t, req)
			if _, ok := f.storage.object(reserved.StorageKey); ok != tc.stored {
				t.Fatalf("storage holds the bytes = %t after the crash, want %t", ok, tc.stored)
			}

			r := newReconciler(t, media.ReconcilerConfig{Store: f.store, Storage: f.storage, Now: clock.Now})
			report, err := r.Run(ctx, runCorrelation)
			if err != nil {
				t.Fatalf("Run before the TTL: %v", err)
			}
			object := canvas.Object{ID: reserved.AssetID, Kind: upload.objectKind, Content: "ref-1", Transform: placed, Aspect: natural, Z: 1}
			confirmed := media.UploadResult{AssetID: reserved.AssetID, ObjectID: reserved.AssetID, Kind: upload.kind, Usage: media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 5}}
			switch {
			case tc.committed:
				wantReport(t, report, media.Report{Complete: true})
				// S9: while the operation is retained, the reconnecting retry
				// receives the confirmed result without a second effect.
				retry := req
				retry.Body = strings.NewReader("hello")
				if again := f.mustUpload(t, retry); again != confirmed {
					t.Fatalf("retry after the crash = %+v, want %+v", again, confirmed)
				}
				f.wantCanvas(t, 1, object)
			case tc.quarantined:
				wantReport(t, report, media.Report{Purged: 1, Complete: true})
			default:
				wantReport(t, report, media.Report{Complete: true})
				// An unfinished upload is neither served nor touched.
				f.wantNotServed(t, reserved.AssetID)
				f.wantNoObject(t)
				f.wantUsage(t, 0, 5)
				wantInventory(t, f.store, f.key.TenantID, map[media.State]int64{media.StatePending: tc.pendingBefore})
				if f.storage.deleteCount(reserved.StorageKey) != 0 {
					t.Fatalf("storage deleted %s before the TTL", reserved.StorageKey)
				}
			}

			clock.advance(postgres.DefaultReservationTTL + time.Minute)
			report, err = r.Run(ctx, runCorrelation)
			if err != nil {
				t.Fatalf("Run after the TTL: %v", err)
			}
			if tc.committed {
				wantReport(t, report, media.Report{Complete: true})
				f.wantCanvas(t, 1, object)
				f.wantServed(t, reserved.AssetID, "hello")
				f.wantUsage(t, 5, 0)
				wantInventory(t, f.store, f.key.TenantID, map[media.State]int64{media.StateReady: 1})
				if f.storage.deleteCount(reserved.StorageKey) != 0 || f.storage.objectCount() != 1 {
					t.Fatalf("reconciliation deleted the valid %s", reserved.StorageKey)
				}
				// Once no longer retained, the retry is a new upload of a
				// reference that exists: rejected, without a second object.
				retry := req
				retry.Body = strings.NewReader("hello")
				if result, err := f.uploads.Upload(ctx, retry); !errors.Is(err, media.ErrReferenceExists) {
					t.Fatalf("retry after the retention = %+v, %v; want ErrReferenceExists", result, err)
				}
				f.wantCanvas(t, 1, object)
				f.wantServed(t, reserved.AssetID, "hello")
				f.wantUsage(t, 5, 0)
				if f.storage.objectCount() != 1 {
					t.Fatalf("storage holds %d objects after the retry, want only the confirmed one", f.storage.objectCount())
				}
				return
			}
			if tc.quarantined {
				wantReport(t, report, media.Report{Complete: true})
			} else {
				wantReport(t, report, media.Report{Purged: 1, Complete: true})
			}
			f.wantGone(t, reserved)
			f.wantNoObject(t)
			f.wantUsage(t, 0, 0)
			wantInventory(t, f.store, f.key.TenantID, nil)
			if n := f.storage.deleteCount(reserved.StorageKey); tc.stored && n != 1 {
				t.Fatalf("%s deleted %d times, want exactly once", reserved.StorageKey, n)
			}
			if f.storage.objectCount() != 0 {
				t.Fatalf("storage holds %d objects after the cleanup, want none", f.storage.objectCount())
			}

			// S9: the operation is no longer retained, so the reconnecting
			// retry, of a valid file, is a new upload with a new asset and
			// one object.
			f.inspector.set(valid)
			retry := req
			retry.Body = strings.NewReader("hello")
			again := f.mustUpload(t, retry)
			if again.AssetID == reserved.AssetID || again.ObjectID != again.AssetID || again.Kind != upload.kind {
				t.Fatalf("retry after the cleanup = %+v, want a new asset and object", again)
			}
			f.wantCanvas(t, 1, canvas.Object{ID: again.AssetID, Kind: upload.objectKind, Content: "ref-1", Transform: placed, Aspect: natural, Z: 1})
			f.wantServed(t, again.AssetID, "hello")
			f.wantUsage(t, 5, 0)
			if f.storage.objectCount() != 1 {
				t.Fatalf("storage holds %d objects after the retry, want one", f.storage.objectCount())
			}
		})
	}
}
