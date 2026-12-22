package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// deleteCommits counts the commits the canvas store reports for mediaA.
type deleteCommits struct{ n atomic.Int64 }

func (c *deleteCommits) record(canvas.Key) { c.n.Add(1) }

// mediaObject uploads bytes as reference ref and returns the canvas object
// that points to it: the image or video object of an object-creating
// completion, or, for audio, which no upload places on the canvas yet, an
// audio object created with the reference as its content.
func mediaObject(t *testing.T, store media.Store, canvases canvas.Store, kind media.Kind, bytes int64, ref string) (objectID, assetID string) {
	t.Helper()
	reserved := run(t, store, mediaA, media.Reserve{DeclaredBytes: bytes})
	if kind == media.KindAudio {
		run(t, store, mediaA, media.Complete{AssetID: reserved.AssetID, ReferenceID: ref, Kind: kind})
		created := apply(t, canvases, mediaCanvas(mediaA), canvas.CreateObject{Kind: canvas.KindAudio, Content: ref, Transform: canvas.Transform{Width: 1, Height: 1}})
		return created.ObjectID, reserved.AssetID
	}
	run(t, store, mediaA, media.Complete{AssetID: reserved.AssetID, ReferenceID: ref, Kind: kind, Object: true, ObjectWidth: 16, ObjectHeight: 9})
	return reserved.AssetID, reserved.AssetID
}

// US-010 S11, S14: deleting the canvas object of a media reference removes
// that reference in the delete's transaction; when it was the asset's last
// reference the asset leaves ready and its bytes leave the used quota at
// once, with one media usage record under the delete's operation and
// correlation beside its delete_object record. A retry replays the result
// with no second effect.
func TestDeletingTheLastReferenceOfAMediaObjectReleasesItsQuota(t *testing.T) {
	for _, kind := range []media.Kind{media.KindImage, media.KindGIF, media.KindVideo, media.KindAudio} {
		t.Run(string(kind), func(t *testing.T) {
			commits := &deleteCommits{}
			server := pgtest.Start(t)
			store, pool := openMedia(t, server, []media.CanvasKey{mediaA})
			canvases := postgres.NewCanvasStore(pool, postgres.WithCommitted(commits.record))
			kept, keptAsset := mediaObject(t, store, canvases, kind, 30, "kept")
			object, asset := mediaObject(t, store, canvases, kind, 70, "gone")
			wantUsage(t, store, pool, mediaA, 100, 0)
			before := len(usageRecords(t, pool, mediaA))
			version := storedUsageVersion(t, pool, mediaA)
			hooks := commits.n.Load()

			operation := canvas.Operation{ID: "delete-1", CorrelationID: "corr-delete-1"}
			deleted, err := canvases.Apply(context.Background(), mediaCanvas(mediaA), operation, canvas.DeleteObject{ObjectID: object})
			if err != nil || deleted.ObjectID != object {
				t.Fatalf("DeleteObject = %+v, %v", deleted, err)
			}
			if got := commits.n.Load() - hooks; got != 1 {
				t.Fatalf("commit hook ran %d times, want once", got)
			}
			if state := assetState(t, pool, mediaA, asset); state != string(media.StateDeleting) {
				t.Fatalf("released asset state = %s, want deleting", state)
			}
			wantNotReady(t, store, mediaA, asset)
			if _, err := store.ReadyReference(context.Background(), mediaA, "gone"); !errors.Is(err, media.ErrNotFound) {
				t.Fatalf("ReadyReference(gone) = %v, want ErrNotFound", err)
			}
			if got := storedUsageVersion(t, pool, mediaA); got != version+1 {
				t.Fatalf("usage version %d -> %d, want one bump", version, got)
			}
			records := usageRecords(t, pool, mediaA)
			if len(records) != before+1 {
				t.Fatalf("usage records %d -> %d, want one more", before, len(records))
			}
			last := records[len(records)-1]
			if last.Usage.UsedBytes != 30 || last.Usage.ReservedBytes != 0 || last.Usage.Version != version+1 ||
				last.Event.CorrelationID != operation.CorrelationID {
				t.Fatalf("usage record = %+v usage %+v, want 30 used under %+v", last, *last.Usage, operation)
			}
			var underDelete int
			if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM canvas_outbox WHERE kind = 'media_usage' AND operation_id = $1", operation.ID).Scan(&underDelete); err != nil || underDelete != 1 {
				t.Fatalf("media usage records under the delete = %d, %v; want 1", underDelete, err)
			}
			mutations := objectRecords(t, pool, mediaA)
			if got := mutations[len(mutations)-1]; got.mutation != (canvas.DeleteObject{ObjectID: object}) || got.operationID != operation.ID || got.correlationID != operation.CorrelationID {
				t.Fatalf("last mutation record = %+v, want the delete", got)
			}
			wantUsage(t, store, pool, mediaA, 30, 0)
			if loaded := mustLoad(t, canvases, mediaCanvas(mediaA)); len(loaded.Objects) != 1 || loaded.Objects[0].ID != kept {
				t.Fatalf("objects = %+v, want only %s", loaded.Objects, kept)
			}
			if _, err := store.Ready(context.Background(), mediaA, keptAsset); err != nil {
				t.Fatalf("Ready(kept) = %v", err)
			}

			snapshot := mediaSnapshot(t, pool, mediaA)
			replayed, err := canvases.Apply(context.Background(), mediaCanvas(mediaA), operation, canvas.DeleteObject{ObjectID: object})
			if err != nil || replayed != deleted {
				t.Fatalf("replay = %+v, %v; want %+v", replayed, err, deleted)
			}
			if got := mediaSnapshot(t, pool, mediaA); got != snapshot {
				t.Fatalf("replay changed the store:\n got %+v\nwant %+v", got, snapshot)
			}
		})
	}
}

// US-010 S11: a delete removes only its object's reference; an asset still
// named by another reference stays ready and counted, and nothing about the
// usage changes, nor does deleting a text object or a media object whose
// reference was already detached.
func TestDeletingAnObjectKeepsTheQuotaOfAssetsStillReferenced(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	object, asset := mediaObject(t, store, canvases, media.KindImage, 40, "first")
	run(t, store, mediaA, media.Attach{AssetID: asset, ReferenceID: "second"})
	detached, _ := mediaObject(t, store, canvases, media.KindImage, 5, "detached")
	run(t, store, mediaA, media.Detach{ReferenceID: "detached"})
	text := apply(t, canvases, mediaCanvas(mediaA), canvas.CreateObject{Kind: canvas.KindText, Content: "t", TextSize: 48, Transform: canvas.Transform{Width: 1, Height: 1}})
	wantUsage(t, store, pool, mediaA, 40, 0)
	records := len(usageRecords(t, pool, mediaA))
	version := storedUsageVersion(t, pool, mediaA)

	for _, id := range []string{object, detached, text.ObjectID} {
		apply(t, canvases, mediaCanvas(mediaA), canvas.DeleteObject{ObjectID: id})
	}
	if got := len(usageRecords(t, pool, mediaA)); got != records {
		t.Fatalf("usage records %d -> %d, want none written", records, got)
	}
	if got := storedUsageVersion(t, pool, mediaA); got != version {
		t.Fatalf("usage version %d -> %d, want unchanged", version, got)
	}
	wantUsage(t, store, pool, mediaA, 40, 0)
	if _, err := store.ReadyReference(context.Background(), mediaA, "second"); err != nil {
		t.Fatalf("ReadyReference(second) = %v, want the kept asset", err)
	}
	if _, err := store.ReadyReference(context.Background(), mediaA, "first"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("ReadyReference(first) = %v, want ErrNotFound", err)
	}
}

// US-010 S14: the reference, the asset state, the usage and both outbox
// records commit with the delete or not at all: a failure at COMMIT leaves
// the object, its reference and the counted bytes as they were.
func TestAFailedDeleteKeepsTheObjectItsReferenceAndItsQuota(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	object, asset := mediaObject(t, store, canvases, media.KindImage, 70, "only")
	snapshot := mediaSnapshot(t, pool, mediaA)
	fault := errors.New("crash before commit")
	postgres.SetBeforeCommit(canvases, func(context.Context) error { return fault })
	if _, err := canvases.Apply(context.Background(), mediaCanvas(mediaA), nextOperation(t), canvas.DeleteObject{ObjectID: object}); !errors.Is(err, fault) {
		t.Fatalf("DeleteObject with a commit fault = %v, want %v", err, fault)
	}
	if got := mediaSnapshot(t, pool, mediaA); got != snapshot {
		t.Fatalf("failed delete changed the store:\n got %+v\nwant %+v", got, snapshot)
	}
	if _, err := store.Ready(context.Background(), mediaA, asset); err != nil {
		t.Fatalf("Ready = %v, want the asset kept", err)
	}
	wantUsage(t, store, pool, mediaA, 70, 0)
}

// US-010 S8, S11: deletes lock the canvas, then the quota, then the tenant,
// the order of the media commands, so deletes interleaved with uploads that
// create objects, detaches, and other canvas mutations neither deadlock nor
// lose an effect; and concurrent deletes of one object under different
// operations produce one deleted result: one succeeds, the others find no
// object, and the asset is released once.
func TestConcurrentDeletesUploadsAndDetachesCommit(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	ctx := context.Background()
	const workers, rounds = 6, 4
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for r := range rounds {
				ref := fmt.Sprintf("w%d-r%d", w, r)
				reserved, err := store.Apply(ctx, mediaA, nextMediaOperation(), media.Reserve{DeclaredBytes: 10})
				if err == nil {
					_, err = store.Apply(ctx, mediaA, nextMediaOperation(), media.Complete{AssetID: reserved.AssetID, ReferenceID: ref, Kind: media.KindImage, Object: true, ObjectWidth: 4, ObjectHeight: 4})
				}
				if err == nil {
					_, err = store.Apply(ctx, mediaA, nextMediaOperation(), media.Attach{AssetID: reserved.AssetID, ReferenceID: ref + "-extra"})
				}
				if err == nil {
					_, err = canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: "delete-" + ref}, canvas.DeleteObject{ObjectID: reserved.AssetID})
				}
				if err == nil {
					_, err = store.Apply(ctx, mediaA, nextMediaOperation(), media.Detach{ReferenceID: ref + "-extra"})
				}
				if err == nil {
					_, err = canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: "text-" + ref},
						canvas.CreateObject{Kind: canvas.KindText, Content: "t", TextSize: 48, Transform: canvas.Transform{Width: 1, Height: 1}})
				}
				if err != nil {
					t.Errorf("worker %d round %d: %v", w, r, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	wantUsage(t, store, pool, mediaA, 0, 0)
	if loaded := mustLoad(t, canvases, mediaCanvas(mediaA)); len(loaded.Objects) != workers*rounds {
		t.Fatalf("canvas has %d objects, want the %d texts", len(loaded.Objects), workers*rounds)
	}

	object, asset := mediaObject(t, store, canvases, media.KindImage, 70, "raced")
	revision := mustLoad(t, canvases, mediaCanvas(mediaA)).Revision
	results := make([]error, 8)
	begin := make(chan struct{})
	for i := range results {
		wg.Go(func() {
			<-begin
			_, results[i] = canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: fmt.Sprintf("race-%d", i)}, canvas.DeleteObject{ObjectID: object})
		})
	}
	close(begin)
	wg.Wait()
	deleted := 0
	for i, err := range results {
		switch {
		case err == nil:
			deleted++
		case !errors.Is(err, canvas.ErrNotFound):
			t.Fatalf("delete %d = %v, want success or ErrNotFound", i, err)
		}
	}
	if deleted != 1 {
		t.Fatalf("%d concurrent deletes succeeded, want exactly one", deleted)
	}
	if got := mustLoad(t, canvases, mediaCanvas(mediaA)).Revision; got != revision+1 {
		t.Fatalf("revision %d -> %d, want one bump", revision, got)
	}
	if state := assetState(t, pool, mediaA, asset); state != string(media.StateDeleting) {
		t.Fatalf("asset state = %s, want deleting", state)
	}
	wantUsage(t, store, pool, mediaA, 0, 0)
}
