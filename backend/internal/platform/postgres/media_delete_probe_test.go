package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// US-010 S8, S11: a delete racing a detach of its own reference releases once.
func TestDeleteRacingADetachOfItsReferenceReleasesOnce(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	ctx := context.Background()
	for i := range 12 {
		ref := fmt.Sprintf("race-%d", i)
		object, asset := mediaObject(t, store, canvases, media.KindImage, 50, ref)
		before := len(usageRecords(t, pool, mediaA))
		var deleteErr, detachErr error
		var wg sync.WaitGroup
		begin := make(chan struct{})
		wg.Go(func() {
			<-begin
			_, deleteErr = canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: "del-" + ref}, canvas.DeleteObject{ObjectID: object})
		})
		wg.Go(func() {
			<-begin
			_, detachErr = store.Apply(ctx, mediaA, nextMediaOperation(), media.Detach{ReferenceID: ref})
		})
		close(begin)
		wg.Wait()
		if deleteErr != nil || (detachErr != nil && !errors.Is(detachErr, media.ErrNotFound)) {
			t.Fatalf("round %d: delete %v, detach %v", i, deleteErr, detachErr)
		}
		if got := len(usageRecords(t, pool, mediaA)) - before; got != 1 {
			t.Fatalf("round %d: %d usage records, want one", i, got)
		}
		if s := assetState(t, pool, mediaA, asset); s != string(media.StateDeleting) {
			t.Fatalf("round %d: asset %s", i, s)
		}
		wantUsage(t, store, pool, mediaA, 0, 0)
	}
}

// US-010 S16: the same operation ID with another payload is a conflict that changes nothing.
func TestDeleteOperationConflictKeepsMedia(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	ctx := context.Background()
	first, _ := mediaObject(t, store, canvases, media.KindImage, 40, "first")
	second, _ := mediaObject(t, store, canvases, media.KindImage, 60, "second")
	op := canvas.Operation{ID: "del-same", CorrelationID: "0123456789abcdef0123456789abcdef"}
	if _, err := canvases.Apply(ctx, mediaCanvas(mediaA), op, canvas.DeleteObject{ObjectID: first}); err != nil {
		t.Fatal(err)
	}
	snapshot := mediaSnapshot(t, pool, mediaA)
	for _, m := range []canvas.Mutation{canvas.DeleteObject{ObjectID: second}, canvas.SetDimensions{Dimensions: canvas.Dimensions{Width: 1280, Height: 720}}} {
		if _, err := canvases.Apply(ctx, mediaCanvas(mediaA), op, m); !errors.Is(err, canvas.ErrOperationConflict) {
			t.Fatalf("%T under the same operation = %v, want conflict", m, err)
		}
	}
	if got := mediaSnapshot(t, pool, mediaA); got != snapshot {
		t.Fatalf("conflict changed the store:\n got %+v\nwant %+v", got, snapshot)
	}
	wantUsage(t, store, pool, mediaA, 60, 0)
}

// US-010 S12: a cross-tenant delete is not found and leaves both tenants byte-identical.
func TestDeleteOfAnotherTenantsObjectIDChangesNothing(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA, mediaB})
	canvases := postgres.NewCanvasStore(pool)
	object, _ := mediaObject(t, store, canvases, media.KindImage, 40, "shared-name")
	run(t, store, mediaB, media.Reserve{DeclaredBytes: 5})
	a, b := mediaSnapshot(t, pool, mediaA), mediaSnapshot(t, pool, mediaB)
	if _, err := canvases.Apply(context.Background(), mediaCanvas(mediaB), nextOperation(t), canvas.DeleteObject{ObjectID: object}); !errors.Is(err, canvas.ErrNotFound) {
		t.Fatalf("cross-tenant delete = %v, want ErrNotFound", err)
	}
	if mediaSnapshot(t, pool, mediaA) != a || mediaSnapshot(t, pool, mediaB) != b {
		t.Fatal("cross-tenant delete changed a store")
	}
	wantUsage(t, store, pool, mediaA, 40, 0)
}

// US-010 risk 4: deletes vs dimension changes, object completions, abandons and Collect never deadlock.
func TestDeleteLockOrderUnderMixedLoad(t *testing.T) {
	store, pool := openMedia(t, pgtest.Start(t), []media.CanvasKey{mediaA})
	canvases := postgres.NewCanvasStore(pool)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 256)
	for w := range 4 {
		wg.Go(func() {
			for r := range 5 {
				ref := fmt.Sprintf("d%d-%d", w, r)
				res, err := store.Apply(ctx, mediaA, nextMediaOperation(), media.Reserve{DeclaredBytes: 7})
				if err == nil {
					_, err = store.Apply(ctx, mediaA, nextMediaOperation(), media.Complete{AssetID: res.AssetID, ReferenceID: ref, Kind: media.KindImage, Object: true, ObjectWidth: 4, ObjectHeight: 4})
				}
				if err == nil {
					_, err = canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: "del-" + ref}, canvas.DeleteObject{ObjectID: res.AssetID})
				}
				if err != nil {
					errs <- fmt.Errorf("delete %d/%d: %w", w, r, err)
					return
				}
			}
		})
		wg.Go(func() {
			for r := range 5 {
				d := canvas.Dimensions{Width: 1280 + 2*r + w, Height: 720}
				if _, err := canvases.Apply(ctx, mediaCanvas(mediaA), canvas.Operation{ID: fmt.Sprintf("dim-%d-%d", w, r)}, canvas.SetDimensions{Dimensions: d}); err != nil {
					errs <- fmt.Errorf("dimensions %d/%d: %w", w, r, err)
					return
				}
			}
		})
		wg.Go(func() {
			for r := range 5 {
				res, err := store.Apply(ctx, mediaA, nextMediaOperation(), media.Reserve{DeclaredBytes: 3})
				if err == nil {
					_, err = store.Apply(ctx, mediaA, nextMediaOperation(), media.Abandon{AssetID: res.AssetID, Reason: media.AbandonCancelled})
				}
				if err == nil {
					_, err = store.Collect(ctx, 10)
				}
				if err != nil {
					errs <- fmt.Errorf("abandon %d/%d: %w", w, r, err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	wantUsage(t, store, pool, mediaA, 0, 0)
}
