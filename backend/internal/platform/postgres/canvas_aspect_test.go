package postgres_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// US-009 S8 (D1): image and video objects store the aspect they keep, the
// given one or their creation size; text and audio store none. It survives a
// restart and a transform.
func TestObjectsKeepTheirAspectAfterRestart(t *testing.T) {
	server := pgtest.Start(t)
	store, _ := openStore(t, server)
	mustCreate(t, store, tenantA)
	image := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindImage, Content: "asset-1", Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}})
	video := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindVideo, Content: "asset-2", Transform: canvas.Transform{Width: 640, Height: 360}})
	text := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}})
	audio := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindAudio, Content: "asset-3", Transform: canvas.Transform{Width: 10, Height: 10}})
	moved := canvas.Transform{X: 3, Y: 4, Width: 101, Height: 57, Rotation: 30}
	raised := apply(t, store, tenantA, canvas.SetTransform{ObjectID: image.ObjectID, Transform: moved})

	server.Restart(t)
	store, _ = openStore(t, server)
	want := []canvas.Object{
		{ID: video.ObjectID, Kind: canvas.KindVideo, Content: "asset-2", Transform: canvas.Transform{Width: 640, Height: 360}, Aspect: canvas.Aspect{Width: 640, Height: 360}, Z: video.Z},
		{ID: text.ObjectID, Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}, Z: text.Z},
		{ID: audio.ObjectID, Kind: canvas.KindAudio, Content: "asset-3", Transform: canvas.Transform{Width: 10, Height: 10}, Z: audio.Z},
		{ID: image.ObjectID, Kind: canvas.KindImage, Content: "asset-1", Transform: moved, Aspect: canvas.Aspect{Width: 1920, Height: 1080}, Z: raised.Z},
	}
	if got := mustLoad(t, store, tenantA).Objects; !reflect.DeepEqual(got, want) {
		t.Fatalf("objects after restart:\n got %+v\nwant %+v", got, want)
	}
}

// outboxCount counts the outbox records of key's canvas.
func outboxCount(t *testing.T, pool *pgxpool.Pool, key canvas.Key) int {
	t.Helper()
	return count(t, pool, "SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND canvas_id = $2", key.TenantID, key.CanvasID)
}

// US-009 S6, S8: a transform that would stretch an image or video is
// refused without changing the canvas, its order, its retained operations,
// or its outbox; a transform that keeps the stored aspect, also after
// earlier resizes, goes on top. Text resizes freely.
func TestTransformKeepsTheAspectOrChangesNothing(t *testing.T) {
	store, pool := openStore(t, pgtest.Start(t))
	mustCreate(t, store, tenantA)
	wide := canvas.Aspect{Width: 1920, Height: 1080}
	image := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindImage, Content: "asset-1", Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: wide})
	video := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindVideo, Content: "asset-2", Transform: canvas.Transform{Width: 640, Height: 360}})
	text := apply(t, store, tenantA, canvas.CreateObject{Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}})
	// 17x10 keeps 16:9; 1920x1129 keeps 17x10 but not 16:9.
	apply(t, store, tenantA, canvas.SetTransform{ObjectID: image.ObjectID, Transform: canvas.Transform{Width: 17, Height: 10}})
	want := mustLoad(t, store, tenantA)
	operations, records := operationRows(t, pool, tenantA), outboxCount(t, pool, tenantA)

	for name, m := range map[string]canvas.SetTransform{
		"stretched image":        {ObjectID: image.ObjectID, Transform: canvas.Transform{Width: 100, Height: 100}},
		"image drifted":          {ObjectID: image.ObjectID, Transform: canvas.Transform{Width: 1920, Height: 1129}},
		"video turned portrait":  {ObjectID: video.ObjectID, Transform: canvas.Transform{Width: 360, Height: 640}},
		"video one pixel taller": {ObjectID: video.ObjectID, Transform: canvas.Transform{Width: 640, Height: 361}},
	} {
		if _, err := store.Apply(context.Background(), tenantA, nextOperation(t), m); !errors.Is(err, canvas.ErrInvalid) {
			t.Fatalf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := store.Apply(context.Background(), tenantA, nextOperation(t), canvas.SetTransform{ObjectID: "missing", Transform: canvas.Transform{Width: 1, Height: 1}}); !errors.Is(err, canvas.ErrNotFound) {
		t.Fatalf("missing object: error = %v, want ErrNotFound", err)
	}
	if got := mustLoad(t, store, tenantA); !reflect.DeepEqual(got, want) {
		t.Fatalf("refused transforms changed the canvas:\n got %+v\nwant %+v", got, want)
	}
	if got := operationRows(t, pool, tenantA); got != operations {
		t.Fatalf("operations = %d, want %d", got, operations)
	}
	if got := outboxCount(t, pool, tenantA); got != records {
		t.Fatalf("outbox records = %d, want %d", got, records)
	}

	kept := canvas.Transform{X: -5, Y: 7, Width: 1920, Height: 1080, Rotation: 359.5}
	result := apply(t, store, tenantA, canvas.SetTransform{ObjectID: image.ObjectID, Transform: kept})
	apply(t, store, tenantA, canvas.SetTransform{ObjectID: text.ObjectID, Transform: canvas.Transform{Width: 7, Height: 300}})
	got := mustLoad(t, store, tenantA)
	if order := objectIDs(got); !reflect.DeepEqual(order, []string{video.ObjectID, image.ObjectID, text.ObjectID}) {
		t.Fatalf("order = %v, want video, image, text", order)
	}
	if o := got.Objects[1]; o.Transform != kept || o.Aspect != wide || o.Z != result.Z {
		t.Fatalf("image = %+v, want %+v with aspect %+v at z %d", o, kept, wide, result.Z)
	}
}

// aspectSchema reports what 00014 adds and the objects it keeps.
type aspectSchema struct {
	version int64
	columns int
	objects string
}

func readAspectSchema(t *testing.T, pool *pgxpool.Pool) aspectSchema {
	t.Helper()
	s := aspectSchema{version: schemaVersion(t, pool)}
	s.columns = count(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'canvas_objects' AND column_name IN ('aspect_width', 'aspect_height')`)
	objects := "SELECT coalesce(string_agg(object_id || ':' || kind || ':' || width || 'x' || height, ',' ORDER BY z), '') FROM canvas_objects"
	if s.columns == 2 {
		objects = "SELECT coalesce(string_agg(object_id || ':' || kind || ':' || width || 'x' || height || ':' || coalesce(aspect_width || 'x' || aspect_height, '-'), ',' ORDER BY z), '') FROM canvas_objects"
	}
	if err := pool.QueryRow(context.Background(), objects).Scan(&s.objects); err != nil {
		t.Fatalf("read objects: %v", err)
	}
	return s
}

// US-009 D1: 00014 backfills the aspect of every existing image and video
// object from its current size and none for other kinds, the check refuses
// a missing, extra, or out-of-range aspect, and Down drops only the aspects,
// so re-applying derives the same ones again.
func TestObjectAspectMigrationBackfillsMediaAndRollsBack(t *testing.T) {
	ctx := context.Background()
	pool, err := postgres.Open(ctx, pgtest.Start(t).DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	provider := migrationProvider(t, pool)
	if _, err := provider.DownTo(ctx, 13); err != nil {
		t.Fatalf("DownTo(13): %v", err)
	}

	exec(t, pool, "INSERT INTO canvases (tenant_id, canvas_id, revision, next_z) VALUES ('tenant-a', 'canvas-1', 4, 5)")
	insertObject := `INSERT INTO canvas_objects (tenant_id, canvas_id, object_id, kind, content, text_size, x, y, width, height, rotation, z)
		VALUES ('tenant-a', 'canvas-1', $1, $2, 'c', $3, 0, 0, $4, $5, 0, $6)`
	exec(t, pool, insertObject, "text-1", "text", 48, 10, 20, 1)
	exec(t, pool, insertObject, "image-1", "image", nil, 1920, 1080, 2)
	exec(t, pool, insertObject, "video-1", "video", nil, 1080, 1920, 3)
	exec(t, pool, insertObject, "audio-1", "audio", nil, 30, 40, 4)
	before := readAspectSchema(t, pool)

	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatalf("UpTo(14): %v", err)
	}
	intact := aspectSchema{version: 14, columns: 2, objects: "text-1:text:10x20:-,image-1:image:1920x1080:1920x1080,video-1:video:1080x1920:1080x1920,audio-1:audio:30x40:-"}
	if got := readAspectSchema(t, pool); got != intact {
		t.Fatalf("after migrating %+v, want %+v", got, intact)
	}
	insertAspect := `INSERT INTO canvas_objects (tenant_id, canvas_id, object_id, kind, content, text_size, x, y, width, height, rotation, z, aspect_width, aspect_height)
		VALUES ('tenant-a', 'canvas-1', 'bad-1', $1, 'c', $2, 0, 0, 10, 10, 0, 9, $3, $4)`
	for _, bad := range []struct {
		name          string
		kind          string
		size          any
		width, height any
	}{
		{"image without an aspect", "image", nil, nil, nil},
		{"video with half an aspect", "video", nil, 16, nil},
		{"image aspect 0", "image", nil, 0, 9},
		{"video aspect beyond 32768", "video", nil, 16, 32769},
		{"text with an aspect", "text", 48, 16, 9},
		{"audio with an aspect", "audio", nil, 16, 9},
	} {
		if _, err := pool.Exec(ctx, insertAspect, bad.kind, bad.size, bad.width, bad.height); err == nil || !strings.Contains(err.Error(), "23514") {
			t.Fatalf("%s: error = %v, want check_violation", bad.name, err)
		}
	}
	if _, err := pool.Exec(ctx, "UPDATE canvas_objects SET aspect_width = NULL WHERE object_id = 'image-1'"); err == nil || !strings.Contains(err.Error(), "23514") {
		t.Fatalf("clearing an image aspect: error = %v, want check_violation", err)
	}

	if _, err := provider.DownTo(ctx, 13); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := readAspectSchema(t, pool); got != before {
		t.Fatalf("after the rollback %+v, want %+v", got, before)
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatalf("UpTo(14) after the rollback: %v", err)
	}
	if got := readAspectSchema(t, pool); got != intact {
		t.Fatalf("after re-applying %+v, want %+v", got, intact)
	}
}
