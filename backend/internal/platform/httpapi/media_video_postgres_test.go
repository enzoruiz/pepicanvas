package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/ingress"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3/s3test"
)

// mp4Box is an ISO file type box with an MP4 major and compatible brand,
// which http.DetectContentType sniffs as video/mp4.
func mp4Box(brand string) []byte {
	box := []byte("\x00\x00\x00\x18ftyp")
	box = append(box, brand...)
	box = append(box, 0, 0, 0, 0)
	box = append(box, brand...)
	return append(box, "isom"...)
}

// mp4Of is n bytes that sniff as video/mp4: the file type box and random
// bytes after it.
func mp4Of(t *testing.T, n int) []byte {
	t.Helper()
	box := mp4Box("mp42")
	return append(box, randomBytes(t, n-len(box))...)
}

// zeros reads zero bytes forever.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// mp4Stream is n bytes that sniff as video/mp4, generated without holding
// them in memory: the file type box and zeros.
func mp4Stream(n int64) io.Reader {
	box := mp4Box("mp42")
	return io.MultiReader(bytes.NewReader(box), io.LimitReader(zeros{}, n-int64(len(box))))
}

// videoObject finds the canvas object id.
func (m *mediaEnv) object(s streamer, id string) *objectJSON {
	for _, o := range m.objects(s) {
		if o.ID == id {
			return &o
		}
	}
	return nil
}

// wantNothingLeft checks that a failed upload of ref left no reservation, no
// stored bytes, no canvas object, and nothing the content route serves.
func (m *mediaEnv) wantNothingLeft(s streamer, used int64, objects int, ref string) {
	m.t.Helper()
	m.wantUsage(s, used, 0)
	m.wantBucket()
	if got := len(m.objects(s)); got != objects {
		m.t.Fatalf("canvas objects %d -> %d", objects, got)
	}
	wantMediaError(m.t, m.content(s.signedIn, s.path, ref), http.StatusNotFound, "not_found", "")
}

// US-012 T3: an upload may declare video/mp4, which creates the video object
// the canvas route lists under the asset ID and the reference serves as
// video/mp4. Another declared video type is an unsupported kind, before
// anything is reserved or read; a declared image type still uploads.
func TestMediaUploadDeclaredVideoTypes(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")

	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	data := mp4Of(t, 4096)
	got := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-video-01", "ref-video", "video/mp4", data), http.StatusCreated)
	m.faults.reset()
	if got.AssetID == "" || got.ObjectID != got.AssetID || got.Kind != "video" || got.Usage != usageFor(4096, 0) {
		t.Fatalf("upload = %+v, want a video asset that is its own object, usage %+v", got, usageFor(4096, 0))
	}
	if object := m.object(alice, got.ObjectID); object == nil || object.Kind != "video" || object.Content != "ref-video" || object.Width != 64 || object.Height != 48 {
		t.Fatalf("canvas object %s = %+v, want a video of ref-video at 64x48", got.ObjectID, object)
	}
	wantContent(t, m.content(alice.signedIn, alice.path, "ref-video"), "video/mp4", got.AssetID, data)
	m.wantBucket()

	used := int64(len(data))
	objects := len(m.objects(alice))
	operations := m.count("SELECT count(*) FROM media_operations")
	for _, contentType := range []string{"video/webm", "video/quicktime", "video/3gpp", "video/mp4v-es", "video/x-matroska", "video/mp4x"} {
		t.Run("refused "+contentType, func(t *testing.T) {
			answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-video-refused", "ref-refused", false),
				contentType, unreadable{t}, 100, authOf(alice.signedIn)...)
			wantMediaError(t, answer, http.StatusUnprocessableEntity, "media_rejected", "unsupported_kind")
			m.wantNothingLeft(alice, used, objects, "ref-refused")
			if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
				t.Fatalf("media operations %d -> %d", operations, got)
			}
		})
	}
	t.Run("declared video/mp4 that inspects as another type", func(t *testing.T) {
		m.faults.set(inspectAs(media.KindImage, "image/png"))
		defer m.faults.reset()
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-video-02", "ref-mismatch", "video/mp4", pngOf(t, 4, 4)),
			http.StatusUnprocessableEntity, "media_rejected", "type_mismatch")
		m.wantNothingLeft(alice, used, objects, "ref-mismatch")
	})
	t.Run("preserve: a declared image still uploads", func(t *testing.T) {
		m.faults.set(inspectAs(media.KindImage, "image/png"))
		defer m.faults.reset()
		image := pngOf(t, 8, 8)
		up := wantUploaded(t, m.uploadAs(alice.signedIn, alice.path, "op-video-03", "ref-png", "image/png", image), used+int64(len(image)), 0)
		wantContent(t, m.content(alice.signedIn, alice.path, "ref-png"), "image/png", up.AssetID, image)
	})
}

// US-012 S2 over HTTP: a declared video of exactly 100 000 000 bytes is
// stored, creates its object, and is served whole; one more byte is rejected
// at the route as too large, before anything is reserved or read. A declared
// image keeps its own 10 000 000-byte limit.
func TestMediaDeclaredVideoByteLimit(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	limit := media.DefaultLimits().MaxVideoBytes
	if limit != 100_000_000 {
		t.Fatalf("MaxVideoBytes = %d, want 100 000 000", limit)
	}
	server := httptest.NewServer(m.http.handler)
	t.Cleanup(server.Close)

	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	res := overNetwork(t, server, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vlimit-01", "ref-01", false), "video/mp4",
		mp4Stream(limit), limit, authOf(alice.signedIn)...)
	m.faults.reset()
	got := strictBody[uploadJSON](t, res, http.StatusCreated)
	if got.Kind != "video" || got.ObjectID != got.AssetID || got.Usage != usageFor(limit, 0) {
		t.Fatalf("upload at the limit = %+v", got)
	}
	m.wantBucket()

	// The served body is the whole file, hashed as it streams.
	served, err := requestOverNetwork(server, http.MethodGet, contentPath(alice.path, "ref-01"), "", nil, 0, withSession(alice.token))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	n, err := io.Copy(digest, served.Body)
	served.Body.Close()
	want := sha256.New()
	if _, err := io.Copy(want, mp4Stream(limit)); err != nil {
		t.Fatal(err)
	}
	if err != nil || served.StatusCode != http.StatusOK || n != limit || !bytes.Equal(digest.Sum(nil), want.Sum(nil)) ||
		served.Header.Get("Content-Type") != "video/mp4" || served.Header.Get("Content-Length") != strconv.FormatInt(limit, 10) {
		t.Fatalf("content = %d, %d bytes, %v, headers %v; want the %d bytes uploaded", served.StatusCode, n, err, served.Header, limit)
	}

	operations := m.count("SELECT count(*) FROM media_operations")
	answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vlimit-02", "ref-02", false),
		"video/mp4", unreadable{t}, limit+1, authOf(alice.signedIn)...)
	wantMediaError(t, answer, http.StatusUnprocessableEntity, "media_rejected", "input_too_large")
	m.wantNothingLeft(alice, limit, 1, "ref-02")
	if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
		t.Fatalf("media operations %d -> %d", operations, got)
	}
	// Preserve: a declared image above the image limit but within the video
	// limit is still too large.
	image := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vlimit-03", "ref-03", false),
		"image/png", unreadable{t}, media.DefaultLimits().MaxImageBytes+1, authOf(alice.signedIn)...)
	wantMediaError(t, image, http.StatusUnprocessableEntity, "media_rejected", "input_too_large")
	m.wantNothingLeft(alice, limit, 1, "ref-03")
	if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
		t.Fatalf("media operations %d -> %d", operations, got)
	}
}

// requestOverNetwork sends one request to server over TCP.
func requestOverNetwork(server *httptest.Server, method, target, contentType string, body io.Reader, length int64, options ...option) (*http.Response, error) {
	r, err := http.NewRequest(method, server.URL+target, body)
	if err != nil {
		return nil, err
	}
	r.ContentLength = length
	r.Header.Set("Origin", origin)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for _, o := range options {
		o(r)
	}
	return server.Client().Do(r)
}

// overNetwork sends one request to server over TCP and reads its answer.
func overNetwork(t *testing.T, server *httptest.Server, method, target, contentType string, body io.Reader, length int64, options ...option) sent {
	t.Helper()
	res, err := requestOverNetwork(server, method, target, contentType, body, length, options...)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer res.Body.Close()
	read, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: read the answer: %v", method, target, err)
	}
	return sent{status: res.StatusCode, header: res.Header, body: string(read)}
}

// dribble sends data in chunks with a pause before each, like a slow client.
type dribble struct {
	data  []byte
	chunk int
	pause time.Duration
}

func (d *dribble) Read(p []byte) (int, error) {
	if len(d.data) == 0 {
		return 0, io.EOF
	}
	time.Sleep(d.pause)
	n := copy(p[:min(len(p), d.chunk)], d.data)
	d.data = d.data[n:]
	return n, nil
}

// US-012 T3: the upload extends its own read and write deadlines, so a body
// that streams for longer than the server's read and write timeouts, and an
// inspection that ends after them, still complete and answer. The same
// server cuts a slow request of another route at its timeout.
func TestMediaUploadOutlivesTheServerTimeouts(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	const timeout = 300 * time.Millisecond
	server := httptest.NewUnstartedServer(m.http.handler)
	server.Config.ReadTimeout = timeout
	server.Config.WriteTimeout = timeout
	server.Start()
	t.Cleanup(server.Close)
	m.faults.set(func(f *mediaFaults) {
		f.inspect = func(_ context.Context, n int64) (media.Inspection, error) {
			// The inspection ends after the write timeout too.
			time.Sleep(2 * timeout)
			return media.Inspection{Kind: media.KindVideo, MediaType: "video/mp4", InputBytes: n, StreamCount: 1, Duration: time.Second,
				Dimensions: media.Dimensions{Width: 64, Height: 48}}, nil
		}
	})
	defer m.faults.reset()

	data := mp4Of(t, 32<<10)
	began := time.Now()
	body := &dribble{data: data, chunk: 2 << 10, pause: timeout / 5}
	answer := overNetwork(t, server, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-slow-01", "ref-slow", false), "video/mp4",
		body, int64(len(data)), authOf(alice.signedIn)...)
	took := time.Since(began)
	up := strictBody[uploadJSON](t, answer, http.StatusCreated)
	if took < 3*timeout {
		t.Fatalf("the upload took %v, not past the %v timeouts", took, timeout)
	}
	if up.Kind != "video" || up.ObjectID != up.AssetID || up.Usage != usageFor(int64(len(data)), 0) {
		t.Fatalf("slow upload = %+v", up)
	}
	m.wantBucket()
	wantContent(t, overNetwork(t, server, http.MethodGet, contentPath(alice.path, "ref-slow"), "", nil, 0, withSession(alice.token)),
		"video/mp4", up.AssetID, data)

	// Preserve: another route keeps the server timeout, so a request body
	// that dribbles past it is cut.
	before := m.load(alice).Dimensions
	slow := &dribble{data: []byte(`{"width":1001,"height":701,"operation_id":"op-slow-02"}`), chunk: 4, pause: timeout / 5}
	res, err := requestOverNetwork(server, http.MethodPut, alice.path+"/dimensions", "application/json", slow, int64(len(slow.data)), authOf(alice.signedIn)...)
	if err == nil {
		defer res.Body.Close()
		if res.StatusCode == http.StatusOK {
			t.Fatalf("a resize body that streamed past the read timeout was accepted")
		}
	}
	if got := m.load(alice).Dimensions; got != before {
		t.Fatalf("dimensions %v -> %v after a cut resize", before, got)
	}
}

// US-012 S6, S7: each content-caused rejection of a declared video reaches
// the client with its own safe reason and nothing of the inspector's output,
// and a rejected, failed, or cancelled video upload releases its reservation
// and leaves no stored bytes, no canvas object, and nothing the content route
// serves; its retry repeats the answer without a second reservation.
func TestMediaVideoFailuresLeaveNothingRecoverable(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	kept := mp4Of(t, 2000)
	keptUp := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vfail-00", "ref-kept", "video/mp4", kept), http.StatusCreated)
	m.faults.reset()
	used, objects := int64(len(kept)), 1
	data := mp4Of(t, 64<<10)

	for i, code := range []media.RejectionCode{
		media.RejectionUnsupportedKind, media.RejectionInvalidMetadata, media.RejectionInputTooLarge, media.RejectionDimensionsExceeded,
		media.RejectionDurationExceeded, media.RejectionStreamCountExceeded, media.RejectionDecodeFailed, media.RejectionResourcesExceeded,
	} {
		t.Run("rejected "+string(code), func(t *testing.T) {
			m.faults.set(func(f *mediaFaults) {
				f.inspect = func(context.Context, int64) (media.Inspection, error) {
					return media.Inspection{}, fmt.Errorf("ffprobe stderr /tmp/stage-video-77 h264 profile: %w", media.Reject(code))
				}
			})
			op, ref := fmt.Sprintf("op-vfail-01-%d", i), fmt.Sprintf("ref-rejected-%d", i)
			wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, op, ref, "video/mp4", data), http.StatusUnprocessableEntity, "media_rejected", string(code))
			m.faults.reset()
			m.wantNothingLeft(alice, used, objects, ref)
			wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, op, ref, "video/mp4", data), http.StatusUnprocessableEntity, "media_rejected", string(code))
			m.wantNothingLeft(alice, used, objects, ref)
			if logs := m.http.logs.String(); strings.Contains(logs, "stage-video-77") || strings.Contains(logs, "h264 profile") {
				t.Fatal("the logs hold the inspector's output")
			}
		})
	}
	t.Run("storage fails", func(t *testing.T) {
		m.faults.set(func(f *mediaFaults) {
			f.failPut = fmt.Errorf("put https://bucket.example.com/assets/x?X-Amz-Signature=decoy")
		})
		answer := m.uploadAs(alice.signedIn, alice.path, "op-vfail-02", "ref-failed", "video/mp4", data)
		m.faults.reset()
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-failed")
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-vfail-02", "ref-failed", "video/mp4", data), http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-failed")
	})
	t.Run("cancelled during the inspection", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		m.faults.set(func(f *mediaFaults) {
			f.inspect = func(context.Context, int64) (media.Inspection, error) {
				cancel()
				return media.Inspection{}, context.Canceled
			}
		})
		answer := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vfail-03", "ref-cancelled", false), "video/mp4",
			bytes.NewReader(data), int64(len(data)), authOf(alice.signedIn)...)
		m.faults.reset()
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-cancelled")
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-vfail-03", "ref-cancelled", "video/mp4", data), http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-cancelled")
	})
	t.Run("cancelled while the body streams", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		body := &stallingBody{prefix: bytes.NewReader(data[:16<<10]), started: make(chan struct{}, 1), release: make(chan struct{})}
		defer close(body.release)
		go func() {
			select {
			case <-body.started:
			case <-time.After(time.Minute):
			}
			cancel()
		}()
		answer := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vfail-04", "ref-streaming", false), "video/mp4",
			body, int64(len(data)), authOf(alice.signedIn)...)
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-streaming")
	})
	// The storage error is logged with its signed query redacted.
	if logs := m.http.logs.String(); strings.Contains(logs, "X-Amz-Signature") || strings.Contains(logs, "=decoy") {
		t.Fatal("the logs hold the signed URL of the storage error")
	}
	wantContent(t, m.content(alice.signedIn, alice.path, "ref-kept"), "video/mp4", keptUp.AssetID, kept)
}

// US-012 S10: a ready video is served whole as video/mp4 to the owner and a
// moderator of its canvas only, without ranges. Two tenants upload under the
// same reference ID; each canvas serves only its own bytes, a reference of
// one tenant is not found from the canvas of the other exactly like a
// missing one, so the answer leaks nothing about it, and another tenant gets
// the canvas route's forbidden. Stored bytes that do not sniff as the
// asset's kind are an internal error. Neither answers nor logs hold a
// storage key, a signed URL, or a credential.
func TestMediaServesVideoToItsCanvasOnly(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	bob := m.streamer(m.op, "bob001", "bob@example.com")
	_, aliceMod := m.moderatorOf(alice, "alicem", "alicemod@example.com")
	_, bobMod := m.moderatorOf(bob, "bobmod", "bobmod@example.com")
	const ref = "ref-clip-7c1d"

	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	aliceData, bobData := mp4Of(t, 3000), mp4Of(t, 5000)
	aliceUp := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vserve-01", ref, "video/mp4", aliceData), http.StatusCreated)
	onlyAlice := mp4Of(t, 700)
	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vserve-02", "ref-only-alice", "video/mp4", onlyAlice), http.StatusCreated)
	bobUp := strictBody[uploadJSON](t, m.uploadAs(bob.signedIn, bob.path, "op-vserve-03", ref, "video/mp4", bobData), http.StatusCreated)
	m.faults.reset()

	served := m.content(alice.signedIn, alice.path, ref)
	wantContent(t, served, "video/mp4", aliceUp.AssetID, aliceData)
	wantContent(t, m.content(aliceMod, alice.path, ref), "video/mp4", aliceUp.AssetID, aliceData)
	wantContent(t, m.content(bob.signedIn, bob.path, ref), "video/mp4", bobUp.AssetID, bobData)
	wantContent(t, m.content(bobMod, bob.path, ref), "video/mp4", bobUp.AssetID, bobData)

	t.Run("no ranges", func(t *testing.T) {
		for _, r := range []string{"bytes=0-", "bytes=0-99", "bytes=100-199", "bytes=-10"} {
			answer := m.content(alice.signedIn, alice.path, ref, func(req *http.Request) { req.Header.Set("Range", r) })
			wantContent(t, answer, "video/mp4", aliceUp.AssetID, aliceData)
			if answer.header.Get("Content-Range") != "" || answer.header.Get("Accept-Ranges") != "" {
				t.Fatalf("Range %s answered with range headers %v", r, answer.header)
			}
		}
	})
	t.Run("HEAD and revalidation", func(t *testing.T) {
		head := m.serveRaw(context.Background(), http.MethodHead, contentPath(alice.path, ref), "", nil, 0, withSession(alice.token))
		if head.status != http.StatusOK || head.body != "" || head.header.Get("Content-Length") != strconv.Itoa(len(aliceData)) ||
			head.header.Get("Content-Type") != "video/mp4" || head.header.Get("ETag") != `"`+aliceUp.AssetID+`"` {
			t.Fatalf("HEAD = %d %q %v", head.status, head.body, head.header)
		}
		etag := `"` + aliceUp.AssetID + `"`
		answer := m.content(alice.signedIn, alice.path, ref, func(r *http.Request) { r.Header.Set("If-None-Match", etag) })
		if answer.status != http.StatusNotModified || answer.body != "" || answer.header.Get("ETag") != etag {
			t.Fatalf("revalidation = %d %q %v", answer.status, answer.body, answer.header)
		}
	})
	t.Run("swapped references", func(t *testing.T) {
		missing := m.content(bob.signedIn, bob.path, "no-such-ref")
		for name, answer := range map[string]sent{
			"owner":     m.content(bob.signedIn, bob.path, "ref-only-alice"),
			"moderator": m.content(bobMod, bob.path, "ref-only-alice"),
		} {
			wantMediaError(t, answer, http.StatusNotFound, "not_found", "")
			if !sameAnswer(answer, missing) {
				t.Fatalf("%s: the other tenant's reference = %v %s, want the answer of a missing one %v %s", name, answer.header, answer.body, missing.header, missing.body)
			}
		}
		for _, s := range []signedIn{bob.signedIn, bobMod} {
			for _, r := range []string{ref, "ref-only-alice", "no-such-ref"} {
				wantMediaError(t, m.content(s, alice.path, r), http.StatusForbidden, "forbidden", "")
			}
			otherCanvas := "/api/tenants/" + alice.tenantID + "/canvases/" + bob.canvasID
			wantMediaError(t, m.content(s, otherCanvas, ref), http.StatusForbidden, "forbidden", "")
		}
		swapped := "/api/tenants/" + bob.tenantID + "/canvases/" + alice.canvasID
		wantMediaError(t, m.content(alice.signedIn, swapped, ref), http.StatusForbidden, "forbidden", "")
		wantMediaError(t, m.serveRaw(context.Background(), http.MethodGet, contentPath(alice.path, ref), "", nil, 0), http.StatusUnauthorized, "unauthorized", "")
	})
	t.Run("stored bytes are not of the asset's kind", func(t *testing.T) {
		// A video whose bytes sniff as a QuickTime file, or as a PNG, and an
		// image whose bytes sniff as MP4, are never served.
		for i, c := range []struct {
			kind      media.Kind
			mediaType string
			data      []byte
		}{
			{media.KindVideo, "video/mp4", append(mp4Box("qt  "), randomBytes(t, 100)...)},
			{media.KindVideo, "video/mp4", pngOf(t, 4, 4)},
			{media.KindImage, "image/png", mp4Of(t, 200)},
		} {
			m.faults.set(inspectAs(c.kind, c.mediaType))
			r := fmt.Sprintf("ref-noise-%d", i)
			strictBody[uploadJSON](t, m.upload(alice.signedIn, alice.path, fmt.Sprintf("op-vserve-04-%d", i), r, false, c.data), http.StatusCreated)
			m.faults.reset()
			answer := m.content(alice.signedIn, alice.path, r)
			wantMediaError(t, answer, http.StatusInternalServerError, "internal", "")
		}
	})

	line := logLine(m.http.logs.String(), "media content served", served.header.Get(httpx.CorrelationHeader))
	if line == nil || line["tenant_id"] != alice.tenantID || line["canvas_id"] != alice.canvasID || line["asset_id"] != aliceUp.AssetID {
		t.Fatalf("serving log = %v", line)
	}
	logs := m.http.logs.String()
	keys := m.storageKeys()
	for _, leaked := range append(keys, ref, "ref-only-alice", alice.token, alice.csrf, bob.token, aliceMod.token, s3test.SecretKey, s3test.AccessKey, "X-Amz-", m.minio.Endpoint) {
		if strings.Contains(logs, leaked) {
			t.Fatalf("logs contain %q", leaked)
		}
		for name, values := range served.header {
			if strings.Contains(strings.Join(values, " "), leaked) {
				t.Fatalf("header %s holds %q", name, leaked)
			}
		}
	}
}

// sameAnswer reports whether two error answers are equal but for their
// correlation and date.
func sameAnswer(a, b sent) bool {
	strip := func(s sent) (http.Header, string) {
		h := s.header.Clone()
		h.Del(httpx.CorrelationHeader)
		h.Del("Date")
		h.Del("Traceparent")
		return h, strings.ReplaceAll(s.body, s.header.Get(httpx.CorrelationHeader), "")
	}
	ha, ba := strip(a)
	hb, bb := strip(b)
	if ba != bb || len(ha) != len(hb) {
		return false
	}
	for k, v := range ha {
		if !slices.Equal(v, hb[k]) {
			return false
		}
	}
	return true
}

func (m *mediaEnv) storageKeys() []string {
	m.t.Helper()
	rows, err := m.pool.Query(context.Background(), "SELECT storage_key FROM media_assets")
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			m.t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

// US-012 S14 (CTRL-IDEM-01): a declared video upload retried after the
// client timed out past its commit, or from a new session, answers the same
// status and body with one asset, one object, and one stored file; a
// different payload under the same operation ID is a conflict; and once the
// retention ends the operation ID is forgotten.
func TestMediaVideoRetriesHaveOneEffect(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	data := mp4Of(t, 9000)
	start := m.clock.Now()

	ctx, cancel := context.WithCancel(context.Background())
	m.faults.set(func(f *mediaFaults) {
		inspectAs(media.KindVideo, "video/mp4")(f)
		f.committed = func(_ context.Context, command media.Command) {
			if _, ok := command.(media.Complete); ok {
				cancel()
			}
		}
	})
	first := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-videm-01", "ref-01", false), "video/mp4",
		bytes.NewReader(data), int64(len(data)), authOf(alice.signedIn)...)
	m.faults.reset()
	up := strictBody[uploadJSON](t, first, http.StatusCreated)
	if up.Kind != "video" || up.ObjectID != up.AssetID || up.Usage != usageFor(9000, 0) {
		t.Fatalf("first answer = %+v", up)
	}
	wantOne := func(t *testing.T) {
		t.Helper()
		m.wantUsage(alice, 9000, 0)
		m.wantBucket()
		if n := len(m.minio.Keys(t)); n != 1 {
			t.Fatalf("bucket holds %d objects, want 1", n)
		}
		if objects := m.objects(alice); len(objects) != 1 || objects[0].ID != up.ObjectID || objects[0].Kind != "video" {
			t.Fatalf("canvas objects = %+v, want the one video", objects)
		}
		if n := m.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'create_object'", alice.tenantID); n != 1 {
			t.Fatalf("create_object outbox records = %d, want 1", n)
		}
	}
	wantOne(t)
	// Neither retry reads the inspector again: an armed rejection is unused.
	m.faults.set(func(f *mediaFaults) {
		f.inspect = func(context.Context, int64) (media.Inspection, error) {
			return media.Inspection{}, media.Reject(media.RejectionDecodeFailed)
		}
	})
	retried := m.uploadAs(alice.signedIn, alice.path, "op-videm-01", "ref-01", "video/mp4", data)
	reconnected := m.http.signIn("alice@example.com")
	again := m.uploadAs(reconnected, alice.path, "op-videm-01", "ref-01", "video/mp4", data)
	m.faults.reset()
	for name, s := range map[string]sent{"after the timeout": retried, "after the reconnection": again} {
		if s.status != first.status || s.body != first.body {
			t.Fatalf("retry %s = %d %s, want %d %s", name, s.status, s.body, first.status, first.body)
		}
	}
	wantOne(t)

	wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-videm-01", "ref-01", "video/mp4", data[:8999]), http.StatusConflict, "conflict", "")
	wantMediaError(t, m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-videm-01", "ref-01", true), "video/mp4",
		bytes.NewReader(data), int64(len(data)), authOf(alice.signedIn)...), http.StatusConflict, "conflict", "")
	wantOne(t)

	m.clock.Set(start.Add(postgres.DefaultOperationRetention - time.Microsecond))
	if s := m.uploadAs(alice.signedIn, alice.path, "op-videm-01", "ref-01", "video/mp4", data); s.body != first.body {
		t.Fatalf("retry before the retention ends = %s, want %s", s.body, first.body)
	}
	// Past the retention the retry is a new upload, which finds its
	// reference taken and stores nothing.
	m.clock.Set(start.Add(postgres.DefaultOperationRetention))
	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-videm-01", "ref-01", "video/mp4", data), http.StatusConflict, "reference_exists", "")
	m.faults.reset()
	wantOne(t)
}

// US-012 S15 (CTRL-WEB-01): a video upload with a hostile or absent Origin,
// or a missing or invalid CSRF token, is refused before the domain and the
// storage, whatever video type and size it declares; with a valid token and
// Origin it is accepted.
func TestMediaVideoUploadChecksOriginAndCSRFFirst(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	limit := media.DefaultLimits().MaxVideoBytes
	for name, refuse := range map[string][]option{
		"hostile Origin": {withOrigin("https://evil.test")},
		"absent Origin":  {withoutOrigin()},
		"missing CSRF":   {withCSRF("")},
		"invalid CSRF":   {withCSRF("not-the-token")},
	} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				contentType string
				length      int64
			}{{"video/mp4", 4096}, {"video/mp4", limit + 1}, {"video/webm", 4096}} {
				answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vweb-01", "ref-01", false),
					c.contentType, unreadable{t}, c.length, append(authOf(alice.signedIn), refuse...)...)
				wantMediaError(t, answer, http.StatusForbidden, "forbidden", "")
			}
			if n := m.count("SELECT count(*) FROM media_operations"); n != 0 {
				t.Fatalf("%d media operations retained", n)
			}
			if n := m.count("SELECT count(*) FROM media_assets"); n != 0 {
				t.Fatalf("%d assets written", n)
			}
			m.wantUsage(alice, 0, 0)
			m.wantBucket()
		})
	}
	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	defer m.faults.reset()
	data := mp4Of(t, 4096)
	up := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vweb-01", "ref-01", "video/mp4", data), http.StatusCreated)
	if up.Kind != "video" || up.Usage != usageFor(4096, 0) {
		t.Fatalf("accepted upload = %+v", up)
	}
}

// US-012 S16 (CTRL-RATE-01): video uploads count against the per-account
// upload limit, which answers 429 with Retry-After before anything is
// reserved or read, recovers after its window, and leaves another streamer
// unaffected.
func TestMediaVideoUploadLimitPerAccount(t *testing.T) {
	limits := httpapi.DefaultLimits
	limits.UploadsPerAccount = httpapi.Rate{Limit: 2, Window: time.Hour}
	m := newMediaEnv(t, limits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	bob := m.streamer(m.op, "bob001", "bob@example.com")
	m.faults.set(inspectAs(media.KindVideo, "video/mp4"))
	defer m.faults.reset()
	video := func(n int) []byte { return mp4Of(t, n) }

	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vrate-01", "ref-01", "video/mp4", video(100)), http.StatusCreated)
	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vrate-02", "ref-02", "video/mp4", video(200)), http.StatusCreated)
	limited := reasonCount(m.http.ingress, ingress.ReasonRateAccount)
	operations := m.count("SELECT count(*) FROM media_operations")
	for i, contentType := range []string{"video/mp4", "video/webm", "application/octet-stream"} {
		refused := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-vrate-03", "ref-03", false),
			contentType, unreadable{t}, 300, authOf(alice.signedIn)...)
		if got := refused.header.Get("Retry-After"); got != "3600" {
			t.Fatalf("%s: Retry-After = %q, want 3600", contentType, got)
		}
		wantMediaError(t, refused, http.StatusTooManyRequests, "rate_limited", "")
		if got := reasonCount(m.http.ingress, ingress.ReasonRateAccount); got != limited+uint64(i)+1 {
			t.Fatalf("rate_account count = %d, want %d", got, limited+uint64(i)+1)
		}
	}
	if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
		t.Fatalf("media operations %d -> %d", operations, got)
	}
	m.wantUsage(alice, 300, 0)
	m.wantBucket()

	bobUp := strictBody[uploadJSON](t, m.uploadAs(bob.signedIn, bob.path, "op-vrate-04", "ref-04", "video/mp4", video(400)), http.StatusCreated)
	if bobUp.Kind != "video" || bobUp.Usage != usageFor(400, 0) {
		t.Fatalf("bob's upload = %+v", bobUp)
	}
	m.limits.Set(m.limits.Now().Add(time.Hour))
	recovered := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-vrate-03", "ref-03", "video/mp4", video(300)), http.StatusCreated)
	if recovered.Kind != "video" || recovered.Usage != usageFor(600, 0) {
		t.Fatalf("upload after the window = %+v", recovered)
	}
}
