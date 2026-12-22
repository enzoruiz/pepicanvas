package media_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

const correlation = "0123456789abcdef0123456789abcdef"

var (
	errStorage = errors.New("storage unavailable")
	errDeleteA = errors.New("delete failed: first")
	errDeleteB = errors.New("delete failed: second")
)

// fakeStorage is an in-memory object store. A fault, block, or gate can be
// set per method; a block waits until the call's context is done, a gate
// until it is released or the context is done.
type fakeStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    []string
	owners  map[string]media.Owner
	// modified is the modification time of each object, read from now.
	modified map[string]time.Time
	now      func() time.Time
	// deletes counts the successful Delete calls per key.
	deletes map[string]int
	faults  map[string]func(key string) error
	blocks  map[string]bool
	gates   map[string]chan struct{}
	started chan struct{}
	// beforePut runs before Put reads the body.
	beforePut func()
	// overread makes Put read one byte past size and ignore the result, like
	// an S3 transport probing for a longer body.
	overread bool
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{
		objects:  map[string][]byte{},
		owners:   map[string]media.Owner{},
		modified: map[string]time.Time{},
		now:      time.Now,
		deletes:  map[string]int{},
		faults:   map[string]func(string) error{},
		blocks:   map[string]bool{},
		gates:    map[string]chan struct{}{},
		started:  make(chan struct{}, 16),
	}
}

func (s *fakeStorage) Put(ctx context.Context, key string, owner media.Owner, body io.Reader, size int64) error {
	s.mu.Lock()
	s.puts = append(s.puts, key)
	s.owners[key] = owner
	beforePut, overread := s.beforePut, s.overread
	s.mu.Unlock()
	if beforePut != nil {
		beforePut()
	}
	// Like an S3 client given the object size, read exactly size bytes.
	data := make([]byte, size)
	if _, err := io.ReadFull(body, data); err != nil {
		return err
	}
	if overread {
		var extra [1]byte
		_, _ = body.Read(extra[:])
	}
	s.mu.Lock()
	// Like a conditional PUT, an existing object is never replaced.
	if _, exists := s.objects[key]; exists {
		s.mu.Unlock()
		return media.ErrObjectExists
	}
	s.objects[key] = data
	s.modified[key] = s.now()
	s.mu.Unlock()
	// A fault or cancellation after the write leaves an ambiguous object behind.
	return s.interrupt(ctx, "put", key)
}

func (s *fakeStorage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := s.interrupt(ctx, "open", key); err != nil {
		return nil, err
	}
	s.mu.Lock()
	data, ok := s.objects[key]
	s.mu.Unlock()
	if !ok {
		return nil, media.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), nil
}

func (s *fakeStorage) Delete(ctx context.Context, key string) error {
	if err := s.interrupt(ctx, "delete", key); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.objects, key)
	delete(s.owners, key)
	delete(s.modified, key)
	s.deletes[key]++
	s.mu.Unlock()
	return nil
}

// Stat returns the owner recorded by Put, Owned only when it is valid.
func (s *fakeStorage) Stat(ctx context.Context, key string) (media.Object, error) {
	if err := s.interrupt(ctx, "stat", key); err != nil {
		return media.Object{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[key]; !ok {
		return media.Object{}, media.ErrNotFound
	}
	object := media.Object{Key: key, ModifiedAt: s.modified[key]}
	if owner, ok := s.owners[key]; ok && owner.Valid() {
		object.Owner, object.Owned = owner, true
	}
	return object, nil
}

// List returns up to limit objects after the cursor in key order, without owner.
func (s *fakeStorage) List(ctx context.Context, after string, limit int) ([]media.Object, error) {
	if limit <= 0 {
		return nil, media.ErrInvalid
	}
	if err := s.interrupt(ctx, "list", after); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.objects))
	for key := range s.objects {
		if key > after {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var page []media.Object
	for _, key := range keys[:min(limit, len(keys))] {
		page = append(page, media.Object{Key: key, ModifiedAt: s.modified[key]})
	}
	return page, nil
}

func (s *fakeStorage) interrupt(ctx context.Context, method, key string) error {
	s.mu.Lock()
	fault, block, gate := s.faults[method], s.blocks[method], s.gates[method]
	s.mu.Unlock()
	if block {
		s.started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	if gate != nil {
		s.started <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fault != nil {
		if err := fault(key); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *fakeStorage) fail(method string, fault func(key string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[method] = fault
}

func (s *fakeStorage) block(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocks[method] = true
}

func (s *fakeStorage) unblock(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.blocks, method)
}

// hold makes calls of method wait until the returned release runs or their
// context is done.
func (s *fakeStorage) hold(method string) (release func()) {
	gate := make(chan struct{})
	s.mu.Lock()
	s.gates[method] = gate
	s.mu.Unlock()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		delete(s.gates, method)
		s.mu.Unlock()
		close(gate)
	})
}

// plant stores an object directly, as an external write or a restore would,
// with owner metadata unless owner is nil.
func (s *fakeStorage) plant(key string, owner *media.Owner, modifiedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = []byte("planted")
	s.modified[key] = modifiedAt
	delete(s.owners, key)
	if owner != nil {
		s.owners[key] = *owner
	}
}

// relabel replaces the owner metadata and modification time of an object.
func (s *fakeStorage) relabel(key string, owner media.Owner, modifiedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owners[key] = owner
	s.modified[key] = modifiedAt
}

// lose removes an object without counting a Delete, as lost bytes would.
func (s *fakeStorage) lose(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	delete(s.owners, key)
	delete(s.modified, key)
}

func (s *fakeStorage) deleteCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deletes[key]
}

func (s *fakeStorage) object(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[key]
	return data, ok
}

func (s *fakeStorage) objectCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}

func (s *fakeStorage) ownerOf(key string) media.Owner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owners[key]
}

func (s *fakeStorage) putKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.puts...)
}

func failWith(err error) func(string) error {
	return func(string) error { return err }
}

// fakeInspector reads the whole stream and accepts it as an image unless a
// behavior is set.
type fakeInspector struct {
	mu      sync.Mutex
	inspect func(ctx context.Context, data []byte) (media.Inspection, error)
	started chan struct{}
}

func (f *fakeInspector) Inspect(ctx context.Context, r io.Reader) (media.Inspection, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return media.Inspection{}, err
	}
	f.mu.Lock()
	inspect := f.inspect
	f.mu.Unlock()
	if inspect == nil {
		return imageOf(data), nil
	}
	return inspect(ctx, data)
}

func (f *fakeInspector) set(inspect func(ctx context.Context, data []byte) (media.Inspection, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspect = inspect
}

func (f *fakeInspector) reject(rejection *media.Rejection) {
	f.set(func(context.Context, []byte) (media.Inspection, error) { return media.Inspection{}, rejection })
}

// expire makes the inspection run out of its own deadline while the request
// is still alive.
func (f *fakeInspector) expire() {
	f.set(func(ctx context.Context, _ []byte) (media.Inspection, error) {
		inner, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		<-inner.Done()
		return media.Inspection{}, inner.Err()
	})
}

func (f *fakeInspector) block() {
	f.set(func(ctx context.Context, _ []byte) (media.Inspection, error) {
		f.started <- struct{}{}
		<-ctx.Done()
		return media.Inspection{}, ctx.Err()
	})
}

func imageOf(data []byte) media.Inspection {
	return media.Inspection{Kind: media.KindImage, MediaType: "image/png", InputBytes: int64(len(data)), StreamCount: 1, Dimensions: media.Dimensions{Width: 16, Height: 16}}
}

// gifOf is a three-frame GIF whose frames all measure width x height.
func gifOf(data []byte, width, height int) media.Inspection {
	frame := media.Dimensions{Width: width, Height: height}
	return media.Inspection{
		Kind: media.KindGIF, MediaType: "image/gif", InputBytes: int64(len(data)), StreamCount: 1, Dimensions: frame,
		GIFFrameCount: 3, GIFFrameDimensions: []media.Dimensions{frame, frame, frame},
	}
}

// videoOf is a one-second MP4 whose frames all measure width x height.
// audioOf is a one-second audio file of mediaType.
func audioOf(data []byte, mediaType string) media.Inspection {
	return media.Inspection{Kind: media.KindAudio, MediaType: mediaType, InputBytes: int64(len(data)), StreamCount: 1, Duration: time.Second}
}

func videoOf(data []byte, width, height int) media.Inspection {
	return media.Inspection{
		Kind: media.KindVideo, MediaType: "video/mp4", InputBytes: int64(len(data)), StreamCount: 1,
		Dimensions: media.Dimensions{Width: width, Height: height}, Duration: time.Second,
	}
}

// dimensionsRejection obtains a real rejection from the acceptance contract.
func dimensionsRejection(t *testing.T) *media.Rejection {
	t.Helper()
	err := media.Validate(media.Inspection{
		Kind: media.KindImage, InputBytes: 5, StreamCount: 1, Dimensions: media.Dimensions{Width: 5000, Height: 5000},
	}, media.DefaultLimits())
	var rejection *media.Rejection
	if !errors.As(err, &rejection) || rejection.Code() != media.RejectionDimensionsExceeded {
		t.Fatalf("Validate = %v, want a dimensions rejection", err)
	}
	return rejection
}

type server struct {
	store    *postgres.MediaStore
	canvases *postgres.CanvasStore
	pool     *pgxpool.Pool
}

func startServer(t *testing.T, options ...postgres.MediaStoreOption) *server {
	t.Helper()
	ctx := context.Background()
	pg := pgtest.Start(t)
	pool, err := postgres.Open(ctx, pg.DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return &server{store: postgres.NewMediaStore(pool, options...), canvases: postgres.NewCanvasStore(pool), pool: pool}
}

var canvasSeq, operationSeq atomic.Int64

type fixture struct {
	key       media.CanvasKey
	store     *postgres.MediaStore
	canvases  *postgres.CanvasStore
	storage   *fakeStorage
	inspector *fakeInspector
	uploads   *media.Uploads
}

// fixture creates a fresh canvas with its own fake storage and inspector.
func (s *server) fixture(t *testing.T) *fixture {
	t.Helper()
	key := media.CanvasKey{TenantID: "tenant-a", CanvasID: fmt.Sprintf("canvas-%d", canvasSeq.Add(1))}
	return s.fixtureWith(t, key, newFakeStorage())
}

// fixtureWith creates the canvas key over the given storage, which several
// fixtures may share like one bucket.
func (s *server) fixtureWith(t *testing.T, key media.CanvasKey, storage *fakeStorage) *fixture {
	t.Helper()
	if _, err := s.canvases.Create(context.Background(), canvas.Key{TenantID: key.TenantID, CanvasID: key.CanvasID}); err != nil {
		t.Fatalf("Create canvas: %v", err)
	}
	inspector := &fakeInspector{started: make(chan struct{}, 16)}
	return &fixture{key: key, store: s.store, canvases: s.canvases, storage: storage, inspector: inspector, uploads: media.NewUploads(s.store, storage, inspector)}
}

func (f *fixture) canvasKey() canvas.Key {
	return canvas.Key{TenantID: f.key.TenantID, CanvasID: f.key.CanvasID}
}

// wantCanvas checks the committed canvas revision and its objects, bottom first.
func (f *fixture) wantCanvas(t *testing.T, revision int64, objects ...canvas.Object) {
	t.Helper()
	loaded, err := f.canvases.Load(context.Background(), f.canvasKey())
	if err != nil {
		t.Fatalf("Load canvas: %v", err)
	}
	if loaded.Revision != revision || !slices.Equal(loaded.Objects, objects) {
		t.Fatalf("canvas revision %d objects %+v, want revision %d objects %+v", loaded.Revision, loaded.Objects, revision, objects)
	}
}

// wantNoObject checks S7: a failed or cancelled upload left the fresh canvas
// without objects and without a revision.
func (f *fixture) wantNoObject(t *testing.T) {
	t.Helper()
	f.wantCanvas(t, 0)
}

// imageObject is the object a non-replacing image or GIF upload creates; it
// keeps the aspect of its natural size (US-009).
func imageObject(assetID, reference string, z int64, transform canvas.Transform, natural canvas.Aspect) canvas.Object {
	return canvas.Object{ID: assetID, Kind: canvas.KindImage, Content: reference, Transform: transform, Aspect: natural, Z: z}
}

// smallImage is where imageOf's 16x16 image lands on the default canvas,
// and smallAspect the aspect it keeps.
var (
	smallImage  = canvas.Transform{X: 952, Y: 532, Width: 16, Height: 16}
	smallAspect = canvas.Aspect{Width: 16, Height: 16}
)

func (f *fixture) request(content, reference string) media.UploadRequest {
	return media.UploadRequest{
		Key:           f.key,
		Operation:     media.Operation{ID: fmt.Sprintf("upload-%d", operationSeq.Add(1)), CorrelationID: correlation},
		DeclaredBytes: int64(len(content)),
		ReferenceID:   reference,
		Body:          strings.NewReader(content),
	}
}

func (f *fixture) mustUpload(t *testing.T, req media.UploadRequest) media.UploadResult {
	t.Helper()
	result, err := f.uploads.Upload(context.Background(), req)
	if err != nil {
		t.Fatalf("Upload(%s): %v", req.Operation.ID, err)
	}
	return result
}

// reservation replays the committed Reserve stage of req, which returns the
// asset ID and storage key the upload received.
func (f *fixture) reservation(t *testing.T, req media.UploadRequest) media.Result {
	t.Helper()
	replaces := ""
	if req.Replace {
		replaces = req.ReferenceID
	}
	operation := media.Operation{ID: req.Operation.ID + "/reserve", CorrelationID: req.Operation.CorrelationID}
	result, err := f.store.Apply(context.Background(), f.key, operation, media.Reserve{DeclaredBytes: req.DeclaredBytes, ReplacesReference: replaces})
	if err != nil {
		t.Fatalf("replay Reserve of %s: %v", req.Operation.ID, err)
	}
	return result
}

func (f *fixture) wantUsage(t *testing.T, used, reserved int64) {
	t.Helper()
	got, err := f.store.Usage(context.Background(), f.key)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if want := (media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: used, ReservedBytes: reserved}); got != want {
		t.Fatalf("Usage = %+v, want %+v", got, want)
	}
}

// garbage reports whether the asset is listed for deletion (quarantined or
// deleting).
func (f *fixture) garbage(t *testing.T, assetID string) bool {
	t.Helper()
	listed, err := f.store.Collect(context.Background(), 1000)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, item := range listed {
		if item.Key == f.key && item.AssetID == assetID {
			return true
		}
	}
	return false
}

func (f *fixture) wantNotServed(t *testing.T, assetID string) {
	t.Helper()
	if _, err := f.store.Ready(context.Background(), f.key, assetID); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Ready(%s) = %v, want ErrNotFound", assetID, err)
	}
	asset, body, err := f.uploads.Open(context.Background(), f.key, assetID)
	if !errors.Is(err, media.ErrNotFound) || body != nil || asset != (media.Asset{}) {
		t.Fatalf("Open(%s) = %+v, %v, %v; want ErrNotFound", assetID, asset, body, err)
	}
}

// wantGone checks S8: the asset is not served, not listed, and its bytes are
// gone from storage.
func (f *fixture) wantGone(t *testing.T, reserved media.Result) {
	t.Helper()
	f.wantNotServed(t, reserved.AssetID)
	if f.garbage(t, reserved.AssetID) {
		t.Fatalf("asset %s is still listed for deletion, want purged", reserved.AssetID)
	}
	if _, ok := f.storage.object(reserved.StorageKey); ok {
		t.Fatalf("storage still holds %s", reserved.StorageKey)
	}
}

// wantIsolated checks that the asset is not served but waits for deletion.
func (f *fixture) wantIsolated(t *testing.T, reserved media.Result) {
	t.Helper()
	f.wantNotServed(t, reserved.AssetID)
	if !f.garbage(t, reserved.AssetID) {
		t.Fatalf("asset %s is not listed for deletion", reserved.AssetID)
	}
}

func (f *fixture) wantServed(t *testing.T, assetID, content string) media.Asset {
	t.Helper()
	asset, body, err := f.uploads.Open(context.Background(), f.key, assetID)
	if err != nil {
		t.Fatalf("Open(%s): %v", assetID, err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read %s: %v", assetID, err)
	}
	if string(data) != content {
		t.Fatalf("Open(%s) bytes = %q, want %q", assetID, data, content)
	}
	return asset
}

// cancelWhenStarted cancels the returned context once started receives.
func cancelWhenStarted(t *testing.T, started <-chan struct{}) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		select {
		case <-started:
			cancel()
		case <-time.After(30 * time.Second):
		}
	}()
	return ctx
}

func wantRejection(t *testing.T, err error, code media.RejectionCode) *media.Rejection {
	t.Helper()
	var rejection *media.Rejection
	if !errors.As(err, &rejection) || rejection.Code() != code {
		t.Fatalf("Upload error = %v, want rejection %s", err, code)
	}
	if errors.Is(err, media.ErrUploadFailed) {
		t.Fatalf("Upload error = %v, a rejection must not be an upload failure", err)
	}
	return rejection
}

func wantCancelled(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) || errors.Is(err, media.ErrUploadFailed) {
		t.Fatalf("Upload error = %v, want context.Canceled only", err)
	}
}

func wantFailed(t *testing.T, err error, cause error) {
	t.Helper()
	if !errors.Is(err, media.ErrUploadFailed) || !errors.Is(err, cause) {
		t.Fatalf("Upload error = %v, want ErrUploadFailed caused by %v", err, cause)
	}
}

func TestUploadPipeline(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()

	// S3: the declared size is reserved while the bytes are inspected and
	// becomes used quota only after a successful completion.
	t.Run("success reserves while inspecting and consumes on completion", func(t *testing.T) {
		f := srv.fixture(t)
		req := f.request("hello", "ref-1")
		var during media.Usage
		var duringErr error
		f.inspector.set(func(ctx context.Context, data []byte) (media.Inspection, error) {
			during, duringErr = f.store.Usage(ctx, f.key)
			return imageOf(data), nil
		})
		result := f.mustUpload(t, req)
		if duringErr != nil || during != (media.Usage{QuotaBytes: media.QuotaBytes, ReservedBytes: 5}) {
			t.Fatalf("usage during inspection = %+v, %v; want 5 reserved", during, duringErr)
		}
		reserved := f.reservation(t, req)
		want := media.UploadResult{AssetID: reserved.AssetID, ObjectID: reserved.AssetID, Kind: media.KindImage, Usage: media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 5}}
		if result != want {
			t.Fatalf("Upload = %+v, want %+v", result, want)
		}
		f.wantUsage(t, 5, 0)
		f.wantCanvas(t, 1, imageObject(reserved.AssetID, "ref-1", 1, smallImage, smallAspect))
		asset := f.wantServed(t, result.AssetID, "hello")
		wantAsset := media.Asset{ID: reserved.AssetID, State: media.StateReady, Kind: media.KindImage, DeclaredBytes: 5, StorageKey: reserved.StorageKey, References: 1}
		if asset != wantAsset {
			t.Fatalf("Open asset = %+v, want %+v", asset, wantAsset)
		}
		if keys := f.storage.putKeys(); len(keys) != 1 || keys[0] != reserved.StorageKey || f.storage.objectCount() != 1 {
			t.Fatalf("storage puts = %v with %d objects, want one put under %s", keys, f.storage.objectCount(), reserved.StorageKey)
		}
		// TE-013 S5: the object records the asset that owns it.
		if got, want := f.storage.ownerOf(reserved.StorageKey), (media.Owner{Key: f.key, AssetID: reserved.AssetID}); got != want {
			t.Fatalf("stored owner = %+v, want %+v", got, want)
		}
	})

	// S7 reserve stage: a reservation over the quota stores nothing.
	t.Run("reserve over quota stores nothing", func(t *testing.T) {
		f := srv.fixture(t)
		if _, err := f.store.Apply(ctx, f.key, media.Operation{ID: "filler"}, media.Reserve{DeclaredBytes: media.QuotaBytes - 3}); err != nil {
			t.Fatalf("filler Reserve: %v", err)
		}
		_, err := f.uploads.Upload(ctx, f.request("hello", "ref-1"))
		if !errors.Is(err, media.ErrQuotaExceeded) {
			t.Fatalf("Upload = %v, want ErrQuotaExceeded", err)
		}
		f.wantUsage(t, 0, media.QuotaBytes-3)
		if keys := f.storage.putKeys(); len(keys) != 0 || f.storage.objectCount() != 0 {
			t.Fatalf("storage puts = %v, want none", keys)
		}
	})

	t.Run("request cancelled before reserve stores nothing", func(t *testing.T) {
		f := srv.fixture(t)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := f.uploads.Upload(cancelled, f.request("hello", "ref-1"))
		wantCancelled(t, err)
		f.wantUsage(t, 0, 0)
		if keys := f.storage.putKeys(); len(keys) != 0 {
			t.Fatalf("storage puts = %v, want none", keys)
		}
	})

	t.Run("invalid requests reserve nothing", func(t *testing.T) {
		f := srv.fixture(t)
		longest := f.request("hello", "ref-ok")
		longest.Operation.ID = strings.Repeat("o", media.MaxIdentifierBytes-len("/complete"))
		tooLong := f.request("hello", "ref-1")
		tooLong.Operation.ID = strings.Repeat("o", media.MaxIdentifierBytes-len("/complete")+1)
		noBody := f.request("hello", "ref-2")
		noBody.Body = nil
		badReference := f.request("hello", "bad reference")
		zero := f.request("", "ref-3")
		emptyOperation := f.request("hello", "ref-4")
		emptyOperation.Operation.ID = ""
		for name, req := range map[string]media.UploadRequest{"operation too long": tooLong, "nil body": noBody, "bad reference": badReference, "zero bytes": zero, "empty operation": emptyOperation} {
			if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrInvalid) {
				t.Fatalf("%s: Upload = %v, want ErrInvalid", name, err)
			}
		}
		f.wantUsage(t, 0, 0)
		if keys := f.storage.putKeys(); len(keys) != 0 {
			t.Fatalf("storage puts = %v, want none", keys)
		}
		result := f.mustUpload(t, longest)
		f.wantServed(t, result.AssetID, "hello")
	})

	// S7, S8, S10: every failure or cancellation after the reservation
	// releases it, deletes the stored bytes, and purges the asset.
	stages := []struct {
		name     string
		body     string
		declared string
		setup    func(t *testing.T, f *fixture) context.Context
		verify   func(t *testing.T, err error)
	}{
		{
			name:   "body shorter than declared",
			body:   "hell",
			verify: func(t *testing.T, err error) { wantFailed(t, err, media.ErrUploadFailed) },
		},
		{
			name:   "body longer than declared",
			body:   "hello!",
			verify: func(t *testing.T, err error) { wantFailed(t, err, media.ErrUploadFailed) },
		},
		{
			name: "body one byte longer than declared, storage reads past the size",
			body: "hello!",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.overread = true
				return ctx
			},
			verify: func(t *testing.T, err error) { wantFailed(t, err, media.ErrUploadFailed) },
		},
		{
			name: "put failure",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.fail("put", failWith(errStorage))
				return ctx
			},
			verify: func(t *testing.T, err error) { wantFailed(t, err, errStorage) },
		},
		{
			name: "put cancelled",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.block("put")
				return cancelWhenStarted(t, f.storage.started)
			},
			verify: wantCancelled,
		},
		{
			name: "open failure",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.fail("open", failWith(errStorage))
				return ctx
			},
			verify: func(t *testing.T, err error) { wantFailed(t, err, errStorage) },
		},
		{
			name: "inspection rejection",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.reject(dimensionsRejection(t))
				return ctx
			},
			verify: func(t *testing.T, err error) {
				wantRejection(t, err, media.RejectionDimensionsExceeded)
				if _, unchanged := err.(*media.Rejection); !unchanged {
					t.Fatalf("Upload error = %#v, want the rejection unchanged", err)
				}
			},
		},
		{
			name:   "inspection timeout",
			setup:  func(t *testing.T, f *fixture) context.Context { f.inspector.expire(); return ctx },
			verify: func(t *testing.T, err error) { wantFailed(t, err, context.DeadlineExceeded) },
		},
		{
			name: "inspection cancelled by the request",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.block()
				return cancelWhenStarted(t, f.inspector.started)
			},
			verify: wantCancelled,
		},
		{
			name: "inspected size differs from declared",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
					inspection := imageOf(data)
					inspection.InputBytes++
					return inspection, nil
				})
				return ctx
			},
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionInvalidMetadata) },
		},
		{
			// US-011 S6: a declared type is checked against the content.
			name:     "declared type differs from the content",
			declared: "image/gif",
			verify: func(t *testing.T, err error) {
				wantRejection(t, err, media.RejectionTypeMismatch)
				if _, unchanged := err.(*media.Rejection); !unchanged {
					t.Fatalf("Upload error = %#v, want the rejection unchanged", err)
				}
			},
		},
		{
			name:     "declared type of undecodable media",
			declared: "image/png",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.reject(media.Reject(media.RejectionDecodeFailed))
				return ctx
			},
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionDecodeFailed) },
		},
		{
			// US-012 S7: a video without a decoded size creates no object.
			name: "video without a decoded size",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return videoOf(data, 0, 0), nil })
				return ctx
			},
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionInvalidMetadata) },
		},
		{
			name: "video whose inspected size differs from declared",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
					inspection := videoOf(data, 640, 360)
					inspection.InputBytes++
					return inspection, nil
				})
				return ctx
			},
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionInvalidMetadata) },
		},
		{
			name:     "declared MP4 of an image",
			declared: "video/mp4",
			verify:   func(t *testing.T, err error) { wantRejection(t, err, media.RejectionTypeMismatch) },
		},
		{
			name:     "video inspection cancelled by the request",
			declared: "video/mp4",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.block()
				return cancelWhenStarted(t, f.inspector.started)
			},
			verify: wantCancelled,
		},
		{
			name: "GIF without decoded frames",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
					inspection := gifOf(data, 10, 10)
					inspection.GIFFrameDimensions = nil
					return inspection, nil
				})
				return ctx
			},
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionInvalidMetadata) },
		},
	}
	for _, stage := range stages {
		t.Run(stage.name, func(t *testing.T) {
			f := srv.fixture(t)
			req := f.request("hello", "ref-1")
			req.DeclaredType = stage.declared
			if stage.body != "" {
				req.Body = strings.NewReader(stage.body)
			}
			uploadCtx := ctx
			if stage.setup != nil {
				uploadCtx = stage.setup(t, f)
			}
			_, err := f.uploads.Upload(uploadCtx, req)
			stage.verify(t, err)
			reserved := f.reservation(t, req)
			f.wantUsage(t, 0, 0)
			f.wantGone(t, reserved)
			if keys := f.storage.putKeys(); len(keys) != 1 || keys[0] != reserved.StorageKey {
				t.Fatalf("storage puts = %v, want one under %s", keys, reserved.StorageKey)
			}
			if f.storage.objectCount() != 0 {
				t.Fatalf("storage holds %d objects, want none", f.storage.objectCount())
			}
			f.wantNoObject(t)
		})
	}

	// S7 complete stage: a failed completion deletes the stored bytes and
	// releases the reservation; the existing asset is untouched.
	t.Run("complete failure deletes the stored bytes", func(t *testing.T) {
		f := srv.fixture(t)
		first := f.mustUpload(t, f.request("first", "ref-1"))
		req := f.request("second", "ref-1")
		if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrReferenceExists) {
			t.Fatalf("Upload = %v, want ErrReferenceExists", err)
		}
		f.wantUsage(t, 5, 0)
		// US-011 S7: the failed completion created no object of its own.
		f.wantCanvas(t, 1, imageObject(first.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantGone(t, f.reservation(t, req))
		f.wantServed(t, first.AssetID, "first")
		if f.storage.objectCount() != 1 {
			t.Fatalf("storage holds %d objects, want only the first", f.storage.objectCount())
		}
	})

	// S5 through the pipeline: no capacity for the replacement keeps the old
	// asset ready with its bytes and stores nothing new.
	t.Run("replacement without capacity keeps the old asset", func(t *testing.T) {
		f := srv.fixture(t)
		old := f.mustUpload(t, f.request("hello", "ref-1"))
		if _, err := f.store.Apply(ctx, f.key, media.Operation{ID: "filler"}, media.Reserve{DeclaredBytes: media.QuotaBytes - 5 - 3}); err != nil {
			t.Fatalf("filler Reserve: %v", err)
		}
		req := f.request("bigger", "ref-1")
		req.Replace = true
		if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrQuotaExceeded) {
			t.Fatalf("Upload = %v, want ErrQuotaExceeded", err)
		}
		f.wantUsage(t, 5, media.QuotaBytes-5-3)
		f.wantServed(t, old.AssetID, "hello")
		if keys := f.storage.putKeys(); len(keys) != 1 || f.storage.objectCount() != 1 {
			t.Fatalf("storage puts = %v with %d objects, want only the old upload", keys, f.storage.objectCount())
		}
	})

	// S9 at pipeline level: a retry after success replays the same result
	// without a second reservation or a second write.
	t.Run("retry after success replays the result", func(t *testing.T) {
		f := srv.fixture(t)
		req := f.request("hello", "ref-1")
		first := f.mustUpload(t, req)
		retry := req
		retry.Body = strings.NewReader("hello")
		again := f.mustUpload(t, retry)
		if again != first || first.ObjectID != first.AssetID {
			t.Fatalf("retry = %+v, want %+v with the asset's object", again, first)
		}
		f.wantUsage(t, 5, 0)
		f.wantCanvas(t, 1, imageObject(first.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantServed(t, first.AssetID, "hello")
		if keys := f.storage.putKeys(); len(keys) != 1 || f.storage.objectCount() != 1 {
			t.Fatalf("storage puts = %v with %d objects, want one", keys, f.storage.objectCount())
		}
		conflicting := req
		conflicting.ReferenceID = "ref-2"
		conflicting.Body = strings.NewReader("hello")
		if _, err := f.uploads.Upload(ctx, conflicting); !errors.Is(err, media.ErrOperationConflict) {
			t.Fatalf("retry with another reference = %v, want ErrOperationConflict", err)
		}
		f.wantUsage(t, 5, 0)
		f.wantCanvas(t, 1, imageObject(first.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantServed(t, first.AssetID, "hello")
	})

	// S9: a retry after an abandoned upload repeats the recorded response
	// without a new reservation or a second write, even when the stage that
	// failed would now succeed.
	retries := []struct {
		name     string
		declared string
		setup    func(t *testing.T, f *fixture) context.Context
		heal     func(f *fixture)
		first    func(t *testing.T, err error)
		verify   func(t *testing.T, err error)
	}{
		{
			name:     "retry after a type mismatch repeats it",
			declared: "image/webp",
			setup:    func(t *testing.T, f *fixture) context.Context { return ctx },
			// Even content of the declared type now repeats the recorded rejection.
			heal: func(f *fixture) {
				f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
					inspection := imageOf(data)
					inspection.MediaType = "image/webp"
					return inspection, nil
				})
			},
			first: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionTypeMismatch) },
			verify: func(t *testing.T, err error) {
				wantRejection(t, err, media.RejectionTypeMismatch)
				if _, unchanged := err.(*media.Rejection); !unchanged {
					t.Fatalf("retry = %#v, want a *Rejection returned unwrapped", err)
				}
			},
		},
		{
			name: "retry after a failure repeats ErrUploadFailed",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.fail("put", failWith(errStorage))
				return ctx
			},
			heal:  func(f *fixture) { f.storage.fail("put", nil) },
			first: func(t *testing.T, err error) { wantFailed(t, err, errStorage) },
			verify: func(t *testing.T, err error) {
				if !errors.Is(err, media.ErrUploadFailed) || errors.Is(err, errStorage) {
					t.Fatalf("retry = %v, want ErrUploadFailed", err)
				}
			},
		},
		{
			name: "retry after a rejection with another outcome repeats the rejection",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.inspector.reject(dimensionsRejection(t))
				return ctx
			},
			heal:  func(f *fixture) { f.inspector.set(nil) },
			first: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionDimensionsExceeded) },
			verify: func(t *testing.T, err error) {
				wantRejection(t, err, media.RejectionDimensionsExceeded)
				if _, unchanged := err.(*media.Rejection); !unchanged {
					t.Fatalf("retry = %#v, want a *Rejection returned unwrapped", err)
				}
			},
		},
		{
			name: "retry after a cancellation repeats ErrUploadFailed",
			setup: func(t *testing.T, f *fixture) context.Context {
				f.storage.block("put")
				return cancelWhenStarted(t, f.storage.started)
			},
			heal:  func(f *fixture) { f.storage.unblock("put") },
			first: wantCancelled,
			verify: func(t *testing.T, err error) {
				if !errors.Is(err, media.ErrUploadFailed) || errors.Is(err, context.Canceled) {
					t.Fatalf("retry = %v, want ErrUploadFailed", err)
				}
			},
		},
	}
	for _, tc := range retries {
		t.Run(tc.name, func(t *testing.T) {
			f := srv.fixture(t)
			req := f.request("hello", "ref-1")
			req.DeclaredType = tc.declared
			_, err := f.uploads.Upload(tc.setup(t, f), req)
			tc.first(t, err)
			tc.heal(f)
			for range 2 {
				retry := req
				retry.Body = strings.NewReader("hello")
				_, err := f.uploads.Upload(ctx, retry)
				tc.verify(t, err)
			}
			f.wantNoObject(t)
			reserved := f.reservation(t, req)
			f.wantUsage(t, 0, 0)
			f.wantGone(t, reserved)
			if keys := f.storage.putKeys(); len(keys) != 1 || keys[0] != reserved.StorageKey {
				t.Fatalf("storage puts = %v, want only the first under %s", keys, reserved.StorageKey)
			}
			if f.storage.objectCount() != 0 {
				t.Fatalf("storage holds %d objects, want none", f.storage.objectCount())
			}
		})
	}

	// A retry after the asset was released and purged replays the response
	// but must not leave the rewritten bytes orphaned in storage.
	t.Run("retry after release does not orphan bytes", func(t *testing.T) {
		f := srv.fixture(t)
		req := f.request("hello", "ref-1")
		first := f.mustUpload(t, req)
		reserved := f.reservation(t, req)
		if _, err := f.store.Apply(ctx, f.key, media.Operation{ID: "detach"}, media.Detach{ReferenceID: "ref-1"}); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		if err := f.storage.Delete(ctx, reserved.StorageKey); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if err := f.store.Purge(ctx, f.key, reserved.AssetID); err != nil {
			t.Fatalf("Purge: %v", err)
		}
		retry := req
		retry.Body = strings.NewReader("hello")
		again, err := f.uploads.Upload(ctx, retry)
		if err != nil || again != first {
			t.Fatalf("retry = %+v, %v; want the replayed %+v", again, err, first)
		}
		f.wantUsage(t, 0, 0)
		f.wantGone(t, reserved)
	})
}

// S8, S9, S10: a concurrent duplicate of an upload never replaces the bytes
// the original validated; it receives the original's result instead.
func TestConcurrentDuplicateKeepsValidatedBytes(t *testing.T) {
	srv := startServer(t)
	f := srv.fixture(t)
	req := f.request("hello", "ref-1")
	duplicate := req
	duplicate.Body = strings.NewReader("evil!")
	f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
		if string(data) != "hello" {
			return media.Inspection{}, dimensionsRejection(t)
		}
		return imageOf(data), nil
	})
	// The duplicate passes its reservation and readiness check, then stalls
	// before writing while the original completes.
	stalled, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	f.storage.beforePut = func() {
		if first.CompareAndSwap(false, true) {
			close(stalled)
			<-release
		}
	}
	type outcome struct {
		result media.UploadResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.uploads.Upload(context.Background(), duplicate)
		done <- outcome{result, err}
	}()
	<-stalled
	original := f.mustUpload(t, req)
	close(release)
	got := <-done
	if got.err != nil || got.result != original {
		t.Fatalf("duplicate = %+v, %v; want the original %+v", got.result, got.err, original)
	}
	f.wantServed(t, original.AssetID, "hello")
	f.wantUsage(t, 5, 0)
	if f.storage.objectCount() != 1 {
		t.Fatalf("storage holds %d objects, want one", f.storage.objectCount())
	}
}

// S9: a retry that arrives while the original is still inspecting its stored
// bytes reports the upload in progress and leaves the original untouched, which
// then completes and is replayed by a later retry.
func TestConcurrentRetryDuringInspectionKeepsTheOriginal(t *testing.T) {
	srv := startServer(t)
	f := srv.fixture(t)
	req := f.request("hello", "ref-1")
	inspecting, release := make(chan struct{}), make(chan struct{})
	f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
		close(inspecting)
		<-release
		return imageOf(data), nil
	})
	type outcome struct {
		result media.UploadResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.uploads.Upload(context.Background(), req)
		done <- outcome{result, err}
	}()
	<-inspecting
	retry := req
	retry.Body = strings.NewReader("hello")
	if _, err := f.uploads.Upload(context.Background(), retry); !errors.Is(err, media.ErrUploadInProgress) {
		close(release)
		t.Fatalf("retry during inspection = %v, want ErrUploadInProgress", err)
	}
	f.wantUsage(t, 0, 5)
	close(release)
	got := <-done
	if got.err != nil {
		t.Fatalf("original = %v, want success", got.err)
	}
	f.wantServed(t, got.result.AssetID, "hello")
	f.wantUsage(t, 5, 0)
	later := req
	later.Body = strings.NewReader("hello")
	if replayed := f.mustUpload(t, later); replayed != got.result {
		t.Fatalf("later retry = %+v, want the original %+v", replayed, got.result)
	}
	if f.storage.objectCount() != 1 {
		t.Fatalf("storage holds %d objects, want the original's only", f.storage.objectCount())
	}
}

// S9: a concurrent duplicate that fails after the original was rejected
// repeats the recorded rejection and leaves no bytes behind.
func TestConcurrentDuplicateRepeatsTheRecordedAbandon(t *testing.T) {
	srv := startServer(t)
	f := srv.fixture(t)
	req := f.request("hello", "ref-1")
	duplicate := req
	duplicate.Body = strings.NewReader("hello")
	f.inspector.reject(dimensionsRejection(t))
	// The original's Put succeeds; the duplicate's, which runs after the
	// original abandoned the upload, fails.
	var puts atomic.Int64
	f.storage.fail("put", func(string) error {
		if puts.Add(1) > 1 {
			return errStorage
		}
		return nil
	})
	// The duplicate passes its lookup and reservation, then stalls before
	// writing while the original is rejected.
	stalled, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	f.storage.beforePut = func() {
		if first.CompareAndSwap(false, true) {
			close(stalled)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.uploads.Upload(context.Background(), duplicate)
		done <- err
	}()
	<-stalled
	_, err := f.uploads.Upload(context.Background(), req)
	wantRejection(t, err, media.RejectionDimensionsExceeded)
	close(release)
	err = <-done
	wantRejection(t, err, media.RejectionDimensionsExceeded)
	if _, unchanged := err.(*media.Rejection); !unchanged {
		t.Fatalf("duplicate = %#v, want a *Rejection returned unwrapped", err)
	}
	f.wantUsage(t, 0, 0)
	f.wantGone(t, f.reservation(t, req))
	if f.storage.objectCount() != 0 {
		t.Fatalf("storage holds %d objects, want none", f.storage.objectCount())
	}
}

// S5, S8: a successful replacement releases the old asset, whose bytes are
// collected by Sweep.
func TestUploadReplacementReleasesOldBytes(t *testing.T) {
	f := startServer(t).fixture(t)
	ctx := context.Background()
	oldReq := f.request("hello", "ref-1")
	old := f.mustUpload(t, oldReq)
	oldReserved := f.reservation(t, oldReq)
	req := f.request("goodbye", "ref-1")
	req.Replace = true
	replaced := f.mustUpload(t, req)
	if replaced.AssetID == old.AssetID || replaced.Usage != (media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 7}) {
		t.Fatalf("replacement = %+v, want a new asset using 7 bytes", replaced)
	}
	f.wantUsage(t, 7, 0)
	asset := f.wantServed(t, replaced.AssetID, "goodbye")
	if asset.References != 1 {
		t.Fatalf("replacement references = %d, want 1", asset.References)
	}
	f.wantIsolated(t, oldReserved)
	purged, err := f.uploads.Sweep(ctx, 10)
	if err != nil || purged != 1 {
		t.Fatalf("Sweep = %d, %v; want 1, nil", purged, err)
	}
	f.wantGone(t, oldReserved)
	f.wantServed(t, replaced.AssetID, "goodbye")
	if f.storage.objectCount() != 1 {
		t.Fatalf("storage holds %d objects, want only the replacement", f.storage.objectCount())
	}
}

// S8, S11: when deleting the bytes fails during cleanup, the asset stays
// isolated (not ready, not served, not counted) until Sweep deletes it.
func TestUploadCleanupFailureIsolatesUntilSweep(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()
	cases := []struct {
		name   string
		setup  func(t *testing.T, f *fixture)
		verify func(t *testing.T, err error)
	}{
		{
			name:   "failed upload stays deleting",
			setup:  func(t *testing.T, f *fixture) { f.storage.fail("open", failWith(errStorage)) },
			verify: func(t *testing.T, err error) { wantFailed(t, err, errStorage) },
		},
		{
			name:   "rejected upload stays quarantined",
			setup:  func(t *testing.T, f *fixture) { f.inspector.reject(dimensionsRejection(t)) },
			verify: func(t *testing.T, err error) { wantRejection(t, err, media.RejectionDimensionsExceeded) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := srv.fixture(t)
			tc.setup(t, f)
			f.storage.fail("delete", failWith(errDeleteA))
			req := f.request("hello", "ref-1")
			_, err := f.uploads.Upload(ctx, req)
			tc.verify(t, err)
			reserved := f.reservation(t, req)
			f.wantUsage(t, 0, 0)
			f.wantIsolated(t, reserved)
			if _, ok := f.storage.object(reserved.StorageKey); !ok {
				t.Fatalf("storage lost %s although Delete failed", reserved.StorageKey)
			}

			f.storage.fail("delete", nil)
			purged, err := f.uploads.Sweep(ctx, 10)
			if err != nil || purged != 1 {
				t.Fatalf("Sweep = %d, %v; want 1, nil", purged, err)
			}
			f.wantUsage(t, 0, 0)
			f.wantGone(t, reserved)
			f.wantNoObject(t)
		})
	}
}

// Sweep deletes and purges every listed asset, continues past a failing
// item, and returns the first error.
func TestSweepContinuesPastFailingItem(t *testing.T) {
	f := startServer(t).fixture(t)
	ctx := context.Background()
	if _, err := f.uploads.Sweep(ctx, 0); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("Sweep(0) = %v, want ErrInvalid", err)
	}
	f.storage.fail("open", failWith(errStorage))
	f.storage.fail("delete", failWith(errDeleteA))
	for i := range 3 {
		_, err := f.uploads.Upload(ctx, f.request("hello", fmt.Sprintf("ref-%d", i)))
		wantFailed(t, err, errStorage)
	}
	listed, err := f.store.Collect(ctx, 10)
	if err != nil || len(listed) != 3 {
		t.Fatalf("Collect = %d items, %v; want 3", len(listed), err)
	}
	failing := map[string]error{listed[0].StorageKey: errDeleteA, listed[2].StorageKey: errDeleteB}
	f.storage.fail("delete", func(key string) error { return failing[key] })

	purged, err := f.uploads.Sweep(ctx, 10)
	if purged != 1 || !errors.Is(err, errDeleteA) || errors.Is(err, errDeleteB) {
		t.Fatalf("Sweep = %d, %v; want 1 and the first error only", purged, err)
	}
	f.wantGone(t, media.Result{AssetID: listed[1].AssetID, StorageKey: listed[1].StorageKey})
	for _, item := range []media.Garbage{listed[0], listed[2]} {
		f.wantIsolated(t, media.Result{AssetID: item.AssetID, StorageKey: item.StorageKey})
		if _, ok := f.storage.object(item.StorageKey); !ok {
			t.Fatalf("storage lost %s although Delete failed", item.StorageKey)
		}
	}

	f.storage.fail("delete", nil)
	if purged, err := f.uploads.Sweep(ctx, 10); err != nil || purged != 2 {
		t.Fatalf("second Sweep = %d, %v; want 2, nil", purged, err)
	}
	for _, item := range listed {
		f.wantGone(t, media.Result{AssetID: item.AssetID, StorageKey: item.StorageKey})
	}
	f.wantUsage(t, 0, 0)
	if f.storage.objectCount() != 0 {
		t.Fatalf("storage holds %d objects, want none", f.storage.objectCount())
	}
}

// US-016 S9: a deactivation that commits while the bytes are inspected
// rejects the completion; the upload releases its reservation, deletes the
// bytes, and returns ErrInactive. A new upload of the inactive tenant stores
// nothing.
func TestUploadOfADeactivatedTenantReleasesItsReservation(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()
	tenant := "tenant-deactivated"
	if _, err := srv.pool.Exec(ctx, "INSERT INTO tenants (tenant_id, subscription_status) VALUES ($1, 'active')", tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	f := srv.fixtureWith(t, media.CanvasKey{TenantID: tenant, CanvasID: fmt.Sprintf("canvas-%d", canvasSeq.Add(1))}, newFakeStorage())
	f.inspector.set(func(ctx context.Context, data []byte) (media.Inspection, error) {
		if _, err := srv.pool.Exec(ctx, "UPDATE tenants SET subscription_status = 'inactive' WHERE tenant_id = $1", tenant); err != nil {
			return media.Inspection{}, err
		}
		return imageOf(data), nil
	})
	req := f.request("hello", "ref-1")
	if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrInactive) || errors.Is(err, media.ErrUploadFailed) {
		t.Fatalf("Upload error = %v, want ErrInactive", err)
	}
	f.wantUsage(t, 0, 0)
	f.wantGone(t, f.reservation(t, req))

	puts := len(f.storage.putKeys())
	if _, err := f.uploads.Upload(ctx, f.request("again", "ref-2")); !errors.Is(err, media.ErrInactive) {
		t.Fatalf("Upload of an inactive tenant = %v, want ErrInactive", err)
	}
	if got := len(f.storage.putKeys()); got != puts || f.storage.objectCount() != 0 {
		t.Fatalf("inactive upload stored %d objects (%d puts, want %d)", f.storage.objectCount(), got, puts)
	}
	f.wantUsage(t, 0, 0)
	f.wantNoObject(t)
}

// US-011 S8, S9, S14: a non-replacing image or GIF upload creates one image
// object, on top, fitted to the canvas, in the completion's transaction. A
// retry returns the same asset and object without a second object, and a
// different upload under the same operation ID is rejected.
func TestUploadCreatesItsImageObject(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()
	cases := []struct {
		name     string
		declared string
		inspect  func(data []byte) media.Inspection
		kind     media.Kind
		want     canvas.Transform
		natural  canvas.Aspect
	}{
		{"undeclared image at its natural size", "", imageOf, media.KindImage, smallImage, smallAspect},
		{
			name: "declared largest image scaled down to fit", declared: "image/png", kind: media.KindImage,
			inspect: func(data []byte) media.Inspection {
				inspection := imageOf(data)
				inspection.Dimensions = media.Dimensions{Width: 4096, Height: 4096}
				return inspection
			},
			want:    canvas.Transform{X: 420, Width: 1080, Height: 1080},
			natural: canvas.Aspect{Width: 4096, Height: 4096},
		},
		{
			name: "declared GIF at its frame size", declared: "image/gif", kind: media.KindGIF,
			inspect: func(data []byte) media.Inspection { return gifOf(data, 300, 200) },
			want:    canvas.Transform{X: 810, Y: 440, Width: 300, Height: 200},
			natural: canvas.Aspect{Width: 300, Height: 200},
		},
		{
			name: "GIF sliver keeps one pixel", kind: media.KindGIF,
			inspect: func(data []byte) media.Inspection { return gifOf(data, 1, 4096) },
			want:    canvas.Transform{X: 959, Width: 1, Height: 1080},
			natural: canvas.Aspect{Width: 1, Height: 4096},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := srv.fixture(t)
			text, err := f.canvases.Apply(ctx, f.canvasKey(), canvas.Operation{ID: "text-1"},
				canvas.CreateObject{Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}})
			if err != nil {
				t.Fatalf("create text object: %v", err)
			}
			textObject := canvas.Object{ID: text.ObjectID, Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}, Z: 1}
			f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return tc.inspect(data), nil })
			req := f.request("hello", "ref-1")
			req.DeclaredType = tc.declared
			result := f.mustUpload(t, req)
			reserved := f.reservation(t, req)
			want := media.UploadResult{AssetID: reserved.AssetID, ObjectID: reserved.AssetID, Kind: tc.kind, Usage: media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 5}}
			if result != want {
				t.Fatalf("Upload = %+v, want %+v", result, want)
			}
			object := imageObject(reserved.AssetID, "ref-1", 2, tc.want, tc.natural)
			f.wantCanvas(t, 2, textObject, object)
			f.wantServed(t, result.AssetID, "hello")

			for range 2 {
				retry := req
				retry.Body = strings.NewReader("hello")
				if again := f.mustUpload(t, retry); again != result {
					t.Fatalf("retry = %+v, want %+v", again, result)
				}
			}
			conflicting := req
			conflicting.ReferenceID = "ref-2"
			conflicting.Body = strings.NewReader("hello")
			if _, err := f.uploads.Upload(ctx, conflicting); !errors.Is(err, media.ErrOperationConflict) {
				t.Fatalf("different upload under the same operation = %v, want ErrOperationConflict", err)
			}
			f.wantCanvas(t, 2, textObject, object)
			f.wantUsage(t, 5, 0)
			if keys := f.storage.putKeys(); len(keys) != 1 || f.storage.objectCount() != 1 {
				t.Fatalf("storage puts = %v with %d objects, want one", keys, f.storage.objectCount())
			}
		})
	}
}

// US-012 S8, S9, S14: a non-replacing video upload creates one video object,
// on top, fitted to the canvas with its aspect preserved, in the completion's
// transaction. A retry returns the same asset and object without a second
// object, a different upload under the same operation ID is rejected, and a
// replacement moves its reference without an object.
func TestUploadCreatesItsVideoObject(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()
	cases := []struct {
		name          string
		declared      string
		width, height int
		want          canvas.Transform
	}{
		{name: "declared MP4 at its natural size", declared: "video/mp4", width: 640, height: 360, want: canvas.Transform{X: 640, Y: 360, Width: 640, Height: 360}},
		{name: "undeclared landscape 1920x1080 fills the canvas", width: 1920, height: 1080, want: canvas.Transform{Width: 1920, Height: 1080}},
		{name: "portrait 1080x1920 fits by height", declared: "video/mp4", width: 1080, height: 1920, want: canvas.Transform{X: 656, Width: 608, Height: 1080}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := srv.fixture(t)
			text, err := f.canvases.Apply(ctx, f.canvasKey(), canvas.Operation{ID: "text-1"},
				canvas.CreateObject{Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}})
			if err != nil {
				t.Fatalf("create text object: %v", err)
			}
			textObject := canvas.Object{ID: text.ObjectID, Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}, Z: 1}
			f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
				return videoOf(data, tc.width, tc.height), nil
			})
			req := f.request("hello", "ref-1")
			req.DeclaredType = tc.declared
			result := f.mustUpload(t, req)
			reserved := f.reservation(t, req)
			want := media.UploadResult{AssetID: reserved.AssetID, ObjectID: reserved.AssetID, Kind: media.KindVideo, Usage: media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 5}}
			if result != want {
				t.Fatalf("Upload = %+v, want %+v", result, want)
			}
			object := canvas.Object{ID: reserved.AssetID, Kind: canvas.KindVideo, Content: "ref-1", Transform: tc.want, Aspect: canvas.Aspect{Width: tc.width, Height: tc.height}, Z: 2}
			f.wantCanvas(t, 2, textObject, object)
			f.wantServed(t, result.AssetID, "hello")

			for range 2 {
				retry := req
				retry.Body = strings.NewReader("hello")
				if again := f.mustUpload(t, retry); again != result {
					t.Fatalf("retry = %+v, want %+v", again, result)
				}
			}
			conflicting := req
			conflicting.ReferenceID = "ref-2"
			conflicting.Body = strings.NewReader("hello")
			if _, err := f.uploads.Upload(ctx, conflicting); !errors.Is(err, media.ErrOperationConflict) {
				t.Fatalf("different upload under the same operation = %v, want ErrOperationConflict", err)
			}
			f.wantCanvas(t, 2, textObject, object)
			f.wantUsage(t, 5, 0)
			if keys := f.storage.putKeys(); len(keys) != 1 || f.storage.objectCount() != 1 {
				t.Fatalf("storage puts = %v with %d objects, want one", keys, f.storage.objectCount())
			}
		})
	}

	t.Run("replacement creates none", func(t *testing.T) {
		f := srv.fixture(t)
		f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return videoOf(data, 640, 360), nil })
		original := f.mustUpload(t, f.request("hello", "ref-1"))
		videoObject := canvas.Object{ID: original.AssetID, Kind: canvas.KindVideo, Content: "ref-1", Transform: canvas.Transform{X: 640, Y: 360, Width: 640, Height: 360}, Aspect: canvas.Aspect{Width: 640, Height: 360}, Z: 1}
		req := f.request("goodbye", "ref-1")
		req.Replace = true
		replaced := f.mustUpload(t, req)
		if replaced.ObjectID != "" || replaced.AssetID == original.AssetID || replaced.Kind != media.KindVideo {
			t.Fatalf("replacement = %+v, want a new video asset without an object", replaced)
		}
		retry := req
		retry.Body = strings.NewReader("goodbye")
		if again := f.mustUpload(t, retry); again != replaced {
			t.Fatalf("retry of the replacement = %+v, want %+v", again, replaced)
		}
		f.wantCanvas(t, 1, videoObject)
		f.wantUsage(t, 7, 0)
	})

	// US-012 S7: a failed video completion creates no object of its own.
	t.Run("failed completion creates none", func(t *testing.T) {
		f := srv.fixture(t)
		first := f.mustUpload(t, f.request("first", "ref-1"))
		f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return videoOf(data, 640, 360), nil })
		req := f.request("second", "ref-1")
		if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrReferenceExists) {
			t.Fatalf("Upload = %v, want ErrReferenceExists", err)
		}
		f.wantUsage(t, 5, 0)
		f.wantCanvas(t, 1, imageObject(first.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantGone(t, f.reservation(t, req))
		if f.storage.objectCount() != 1 {
			t.Fatalf("storage holds %d objects, want only the first", f.storage.objectCount())
		}
	})
}

// US-014 S8, S9, S14: a non-replacing MP3 or WAV upload creates one audio
// control, an audio object at the 1x1 control transform at the origin, on
// top, in the completion's transaction. A retry returns the same asset and
// object without a second object, a different upload under the same
// operation ID is rejected, a replacement moves its reference without an
// object, and a failed completion creates none.
func TestUploadCreatesItsAudioControl(t *testing.T) {
	srv := startServer(t)
	ctx := context.Background()
	for _, declared := range []string{"", "audio/mpeg", "audio/wav"} {
		t.Run("declared "+declared, func(t *testing.T) {
			f := srv.fixture(t)
			text, err := f.canvases.Apply(ctx, f.canvasKey(), canvas.Operation{ID: "text-1"},
				canvas.CreateObject{Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}})
			if err != nil {
				t.Fatalf("create text object: %v", err)
			}
			textObject := canvas.Object{ID: text.ObjectID, Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 10, Height: 10}, Z: 1}
			mediaType := declared
			if mediaType == "" {
				mediaType = "audio/mpeg"
			}
			f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return audioOf(data, mediaType), nil })
			req := f.request("hello", "ref-1")
			req.DeclaredType = declared
			result := f.mustUpload(t, req)
			reserved := f.reservation(t, req)
			want := media.UploadResult{AssetID: reserved.AssetID, ObjectID: reserved.AssetID, Kind: media.KindAudio, Usage: media.Usage{QuotaBytes: media.QuotaBytes, UsedBytes: 5}}
			if result != want {
				t.Fatalf("Upload = %+v, want %+v", result, want)
			}
			control := canvas.Object{ID: reserved.AssetID, Kind: canvas.KindAudio, Content: "ref-1", Transform: canvas.Transform{Width: 1, Height: 1}, Z: 2}
			f.wantCanvas(t, 2, textObject, control)
			f.wantServed(t, result.AssetID, "hello")

			for range 2 {
				retry := req
				retry.Body = strings.NewReader("hello")
				if again := f.mustUpload(t, retry); again != result {
					t.Fatalf("retry = %+v, want %+v", again, result)
				}
			}
			conflicting := req
			conflicting.ReferenceID = "ref-2"
			conflicting.Body = strings.NewReader("hello")
			if _, err := f.uploads.Upload(ctx, conflicting); !errors.Is(err, media.ErrOperationConflict) {
				t.Fatalf("different upload under the same operation = %v, want ErrOperationConflict", err)
			}
			f.wantCanvas(t, 2, textObject, control)
			f.wantUsage(t, 5, 0)
			if keys := f.storage.putKeys(); len(keys) != 1 || f.storage.objectCount() != 1 {
				t.Fatalf("storage puts = %v with %d objects, want one", keys, f.storage.objectCount())
			}
		})
	}

	t.Run("replacement creates none", func(t *testing.T) {
		f := srv.fixture(t)
		f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) { return audioOf(data, "audio/wav"), nil })
		original := f.mustUpload(t, f.request("hello", "ref-1"))
		control := canvas.Object{ID: original.AssetID, Kind: canvas.KindAudio, Content: "ref-1", Transform: canvas.Transform{Width: 1, Height: 1}, Z: 1}
		req := f.request("goodbye", "ref-1")
		req.Replace = true
		replaced := f.mustUpload(t, req)
		if replaced.ObjectID != "" || replaced.AssetID == original.AssetID || replaced.Kind != media.KindAudio {
			t.Fatalf("replacement = %+v, want a new audio asset without an object", replaced)
		}
		retry := req
		retry.Body = strings.NewReader("goodbye")
		if again := f.mustUpload(t, retry); again != replaced {
			t.Fatalf("retry of the replacement = %+v, want %+v", again, replaced)
		}
		f.wantCanvas(t, 1, control)
		f.wantUsage(t, 7, 0)
	})

	// S7: a failed audio completion creates no object and keeps nothing.
	t.Run("failed completion creates none", func(t *testing.T) {
		f := srv.fixture(t)
		first := f.mustUpload(t, f.request("first", "ref-1"))
		f.inspector.set(func(_ context.Context, data []byte) (media.Inspection, error) {
			return audioOf(data, "audio/mpeg"), nil
		})
		req := f.request("second", "ref-1")
		if _, err := f.uploads.Upload(ctx, req); !errors.Is(err, media.ErrReferenceExists) {
			t.Fatalf("Upload = %v, want ErrReferenceExists", err)
		}
		f.wantUsage(t, 5, 0)
		f.wantCanvas(t, 1, imageObject(first.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantGone(t, f.reservation(t, req))
		if f.storage.objectCount() != 1 {
			t.Fatalf("storage holds %d objects, want only the first", f.storage.objectCount())
		}
	})
}

// US-011 S8: a replacement moves its reference and creates no object.
func TestUploadWithoutAnImageObject(t *testing.T) {
	srv := startServer(t)

	t.Run("replacement", func(t *testing.T) {
		f := srv.fixture(t)
		original := f.mustUpload(t, f.request("hello", "ref-1"))
		req := f.request("goodbye", "ref-1")
		req.Replace = true
		replaced := f.mustUpload(t, req)
		if replaced.ObjectID != "" || replaced.AssetID == original.AssetID {
			t.Fatalf("replacement = %+v, want a new asset without an object", replaced)
		}
		retry := req
		retry.Body = strings.NewReader("goodbye")
		if again := f.mustUpload(t, retry); again != replaced {
			t.Fatalf("retry of the replacement = %+v, want %+v", again, replaced)
		}
		f.wantCanvas(t, 1, imageObject(original.AssetID, "ref-1", 1, smallImage, smallAspect))
		f.wantUsage(t, 7, 0)
	})
}

// US-011 S11: concurrent uploads to one canvas, some rejected, each create
// one object only when confirmed, and the final usage is exactly the
// confirmed uploads. Completions lock the canvas before the quota while
// reservations write usage records that reference the canvas, so this also
// exercises the lock order.
func TestConcurrentImageUploadsCountOnlyConfirmedOnes(t *testing.T) {
	f := startServer(t).fixture(t)
	const uploads = 12
	results := make([]media.UploadResult, uploads)
	errs := make([]error, uploads)
	var wg sync.WaitGroup
	for i := range uploads {
		req := f.request(strings.Repeat("x", i+1), fmt.Sprintf("ref-%d", i))
		if i%3 == 2 {
			req.DeclaredType = "image/gif"
		}
		wg.Go(func() { results[i], errs[i] = f.uploads.Upload(context.Background(), req) })
	}
	wg.Wait()
	var used int64
	objects := map[string]canvas.Object{}
	for i := range uploads {
		if i%3 == 2 {
			wantRejection(t, errs[i], media.RejectionTypeMismatch)
			continue
		}
		if errs[i] != nil || results[i].ObjectID != results[i].AssetID {
			t.Fatalf("upload %d = %+v, %v; want success with its object", i, results[i], errs[i])
		}
		used += int64(i + 1)
		objects[results[i].AssetID] = canvas.Object{ID: results[i].AssetID, Kind: canvas.KindImage, Content: fmt.Sprintf("ref-%d", i), Transform: smallImage, Aspect: smallAspect}
	}
	f.wantUsage(t, used, 0)
	loaded, err := f.canvases.Load(context.Background(), f.canvasKey())
	if err != nil {
		t.Fatalf("Load canvas: %v", err)
	}
	if loaded.Revision != int64(len(objects)) || len(loaded.Objects) != len(objects) {
		t.Fatalf("canvas revision %d with %d objects, want %d of each", loaded.Revision, len(loaded.Objects), len(objects))
	}
	for i, object := range loaded.Objects {
		want := objects[object.ID]
		want.Z = int64(i + 1)
		if object != want {
			t.Fatalf("object %d = %+v, want %+v", i, object, want)
		}
	}
	if got := f.storage.objectCount(); got != len(objects) {
		t.Fatalf("storage holds %d objects, want the %d confirmed uploads", got, len(objects))
	}
}
