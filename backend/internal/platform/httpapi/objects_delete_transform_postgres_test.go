package httpapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// US-010 S7 with US-009 (C2 merge): a transform of an image accepted before
// its delete applies and puts it on top; after the delete, a transform of
// it, valid or stretching its aspect, is the forbidden answer without naming
// it, and nothing changes. The text left keeps its place and order, also for
// a fresh process (a reconnection).
func TestPostgresTransformAfterADeleteIsForbidden(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	textBox := canvas.Transform{X: 10, Y: 20, Width: 300, Height: 80}
	text := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-dt-seed-01", "kept", 48)), 1, 1)
	image := p.seedMedia(alice, "op-pg-dt-seed-02", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)

	bobLock := p.lockObject(bob, alice.path, "op-pg-dt-acq-01", image)
	moved := canvas.Transform{X: 10, Y: 20, Width: 960, Height: 540, Rotation: 30}
	expectMutated(t, p.mutateObject(bob, alice.path, setTransform("op-pg-dt-01", bobLock, image, asPlace(moved))), 3, 3)
	p.expectOrder(alice, 3, 3, placed{text, textBox, 1}, placed{image, moved, 3})

	if got := expectMutated(t, p.mutateObject(bob, alice.path, deleteObject("op-pg-dt-02", bobLock, image)), 4, 0); got != image {
		t.Fatalf("deleted object = %s, want %s", got, image)
	}
	for name, body := range map[string]map[string]any{
		"valid transform after the delete":      setTransform("op-pg-dt-03", bobLock, image, place{width: 480, height: 270}),
		"stretching transform after the delete": setTransform("op-pg-dt-04", bobLock, image, place{width: 100, height: 100}),
	} {
		res := p.mutateObject(bob, alice.path, body)
		raw := p.lastBody()
		expectNamedError(t, name, res, http.StatusForbidden, "forbidden")
		if strings.Contains(raw, image) || strings.Contains(raw, "aspect") {
			t.Fatalf("%s: refusal names the object: %s", name, raw)
		}
		p.expectOrder(alice, 4, 4, placed{text, textBox, 1})
	}
	p.expectDeleteRecords(alice, 1)
	if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform'", alice.tenantID); n != 1 {
		t.Fatalf("set_transform records = %d, want 1", n)
	}
	openPGEnv(t, server).http.expectSnapshot(bob, alice.path, placed{text, textBox, 1})
}

// US-010 S7, S8 with US-009 S7: transforms and a delete of one object sent at
// once by its lock holder serialize on the canvas row: the delete commits
// exactly once, every transform committed before it holds a lower revision,
// and every transform after it is the forbidden answer.
func TestPostgresTransformsRacingADeleteNeverOutliveIt(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	image := p.seedMedia(alice, "op-pg-dtr-seed-01", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-dtr-acq-01", image)

	const n = 6
	results := make([]sent, n+1)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n + 1 {
		body := deleteObject("op-pg-dtr-delete", lock, image)
		if i < n {
			body = setTransform(fmt.Sprintf("op-pg-dtr-%d", i), lock, image, place{x: i, width: 960, height: 540})
		}
		wg.Go(func() {
			<-begin
			results[i] = send(p.http.handler, http.MethodPost, alice.path+"/objects/mutations",
				body, withSession(alice.signedIn.token), withCSRF(alice.signedIn.csrf))
		})
	}
	close(begin)
	wg.Wait()
	if results[n].status != http.StatusOK {
		t.Fatalf("delete = %d %s", results[n].status, results[n].body)
	}
	committed := 0
	for i, r := range results[:n] {
		switch r.status {
		case http.StatusOK:
			committed++
		case http.StatusForbidden:
			if strings.Contains(r.body, image) {
				t.Fatalf("transform %d refusal names the object: %s", i, r.body)
			}
		default:
			t.Fatalf("transform %d = %d %s", i, r.status, r.body)
		}
	}
	// Every committed transform precedes the delete, which is the last
	// revision: 1 for the seed, one per committed transform, one for the delete.
	if loaded := p.load(alice); loaded.Revision != int64(committed+2) || len(loaded.Objects) != 0 {
		t.Fatalf("stored canvas = %+v, want revision %d and no object (%d transforms committed)", loaded, committed+2, committed)
	}
	if got := p.count("SELECT count(*) FROM canvas_operations WHERE tenant_id = $1", alice.tenantID); got != committed+2 {
		t.Fatalf("canvas_operations rows = %d, want %d", got, committed+2)
	}
	p.expectDeleteRecords(alice, 1)
	if got := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform'", alice.tenantID); got != committed {
		t.Fatalf("set_transform records = %d, want %d", got, committed)
	}
	if got := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'delete_object' AND revision = $2", alice.tenantID, committed+2); got != 1 {
		t.Fatalf("the delete is not the last revision (%d transforms committed)", committed)
	}
}
