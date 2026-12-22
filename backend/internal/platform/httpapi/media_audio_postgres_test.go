package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// id3Header is an empty ID3v2.4 tag, which media.SniffAudio names MP3.
var id3Header = []byte("ID3\x04\x00\x00\x00\x00\x00\x00")

// mp3Of is n bytes that sniff as MP3: an ID3 tag and random bytes after it.
func mp3Of(t *testing.T, n int) []byte {
	t.Helper()
	return append(bytes.Clone(id3Header), randomBytes(t, n-len(id3Header))...)
}

// wavOf is n bytes that sniff as WAV: a RIFF WAVE header and random bytes.
func wavOf(t *testing.T, n int) []byte {
	t.Helper()
	header := []byte("RIFF\x00\x00\x00\x00WAVEfmt ")
	binary.LittleEndian.PutUint32(header[4:], uint32(n-8))
	return append(header, randomBytes(t, n-len(header))...)
}

// mp3Stream is n bytes that sniff as MP3, generated without holding them in
// memory: the ID3 tag and zeros.
func mp3Stream(n int64) io.Reader {
	return io.MultiReader(bytes.NewReader(id3Header), io.LimitReader(zeros{}, n-int64(len(id3Header))))
}

// wantAudioControl checks US-014 S8: the canvas route lists the upload's
// audio control under the asset ID, at the 1x1 control transform.
func (m *mediaEnv) wantAudioControl(s streamer, up uploadJSON, ref string) {
	m.t.Helper()
	object := m.object(s, up.ObjectID)
	if up.ObjectID != up.AssetID || object == nil || *object != (objectJSON{ID: up.AssetID, Kind: "audio", Content: ref, Width: 1, Height: 1}) {
		m.t.Fatalf("canvas object of %+v = %+v, want the audio control of %s", up, object, ref)
	}
}

// US-014 T4: an upload may declare audio/mpeg or audio/wav, which creates
// the audio control the canvas route lists and the reference serves as that
// type. Another declared audio type is an unsupported kind, before anything
// is reserved or read; a declared type the inspection contradicts is a type
// mismatch, and an undeclared audio still uploads.
func TestMediaUploadDeclaredAudioTypes(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")

	used := int64(0)
	for _, c := range []struct {
		contentType string
		data        []byte
	}{{"audio/mpeg", mp3Of(t, 4096)}, {"audio/wav", wavOf(t, 2048)}} {
		m.faults.set(inspectAs(media.KindAudio, c.contentType))
		ref := "ref-" + strings.TrimPrefix(c.contentType, "audio/")
		got := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-audio-"+ref, ref, c.contentType, c.data), http.StatusCreated)
		m.faults.reset()
		used += int64(len(c.data))
		if got.AssetID == "" || got.Kind != "audio" || got.Usage != usageFor(used, 0) {
			t.Fatalf("upload = %+v, want an audio asset, usage %+v", got, usageFor(used, 0))
		}
		m.wantAudioControl(alice, got, ref)
		wantContent(t, m.content(alice.signedIn, alice.path, ref), c.contentType, got.AssetID, c.data)
	}
	m.wantBucket()

	objects := len(m.objects(alice))
	operations := m.count("SELECT count(*) FROM media_operations")
	for _, contentType := range []string{"audio/flac", "audio/ogg", "audio/mp4", "audio/aac", "audio/webm", "audio/x-wav", "audio/wave", "audio/mp3", "audio/mpegx"} {
		t.Run("refused "+contentType, func(t *testing.T) {
			answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-audio-refused", "ref-refused", false),
				contentType, unreadable{t}, 100, authOf(alice.signedIn)...)
			wantMediaError(t, answer, http.StatusUnprocessableEntity, "media_rejected", "unsupported_kind")
			m.wantNothingLeft(alice, used, objects, "ref-refused")
			if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
				t.Fatalf("media operations %d -> %d", operations, got)
			}
		})
	}
	t.Run("declared audio/wav that inspects as MP3", func(t *testing.T) {
		m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
		defer m.faults.reset()
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-audio-02", "ref-mismatch", "audio/wav", mp3Of(t, 512)),
			http.StatusUnprocessableEntity, "media_rejected", "type_mismatch")
		m.wantNothingLeft(alice, used, objects, "ref-mismatch")
	})
	t.Run("undeclared audio", func(t *testing.T) {
		m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
		defer m.faults.reset()
		data := mp3Of(t, 700)
		up := strictBody[uploadJSON](t, m.upload(alice.signedIn, alice.path, "op-audio-03", "ref-undeclared", false, data), http.StatusCreated)
		if up.Kind != "audio" || up.Usage != usageFor(used+int64(len(data)), 0) {
			t.Fatalf("undeclared upload = %+v", up)
		}
		m.wantAudioControl(alice, up, "ref-undeclared")
		wantContent(t, m.content(alice.signedIn, alice.path, "ref-undeclared"), "audio/mpeg", up.AssetID, data)
	})
}

// US-014 S4, S5 over HTTP: a declared audio of exactly 15 000 000 bytes is
// stored, creates its control, and is served whole; one more byte is
// rejected at the route as too large, before anything is reserved or read.
func TestMediaDeclaredAudioByteLimit(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	limit := media.DefaultLimits().MaxAudioBytes
	if limit != 15_000_000 {
		t.Fatalf("MaxAudioBytes = %d, want 15 000 000", limit)
	}
	server := httptest.NewServer(m.http.handler)
	t.Cleanup(server.Close)

	m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
	res := overNetwork(t, server, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-alimit-01", "ref-01", false), "audio/mpeg",
		mp3Stream(limit), limit, authOf(alice.signedIn)...)
	m.faults.reset()
	got := strictBody[uploadJSON](t, res, http.StatusCreated)
	if got.Kind != "audio" || got.Usage != usageFor(limit, 0) {
		t.Fatalf("upload at the limit = %+v", got)
	}
	m.wantAudioControl(alice, got, "ref-01")
	m.wantBucket()

	served, err := requestOverNetwork(server, http.MethodGet, contentPath(alice.path, "ref-01"), "", nil, 0, withSession(alice.token))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.New()
	n, err := io.Copy(digest, served.Body)
	served.Body.Close()
	want := sha256.New()
	if _, err := io.Copy(want, mp3Stream(limit)); err != nil {
		t.Fatal(err)
	}
	if err != nil || served.StatusCode != http.StatusOK || n != limit || !bytes.Equal(digest.Sum(nil), want.Sum(nil)) ||
		served.Header.Get("Content-Type") != "audio/mpeg" || served.Header.Get("Content-Length") != strconv.FormatInt(limit, 10) {
		t.Fatalf("content = %d, %d bytes, %v, headers %v; want the %d bytes uploaded", served.StatusCode, n, err, served.Header, limit)
	}

	operations := m.count("SELECT count(*) FROM media_operations")
	for _, contentType := range []string{"audio/mpeg", "audio/wav"} {
		answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-alimit-02", "ref-02", false),
			contentType, unreadable{t}, limit+1, authOf(alice.signedIn)...)
		wantMediaError(t, answer, http.StatusUnprocessableEntity, "media_rejected", "input_too_large")
		m.wantNothingLeft(alice, limit, 1, "ref-02")
	}
	if got := m.count("SELECT count(*) FROM media_operations"); got != operations {
		t.Fatalf("media operations %d -> %d", operations, got)
	}
}

// US-014 S6, S7, S10: each content-caused rejection of a declared audio
// reaches the client with its own safe reason and nothing of the
// inspector's output, and a rejected, failed, or cancelled audio upload
// releases its reservation and leaves no stored bytes, no canvas object,
// and nothing the content route serves; its retry repeats the answer.
func TestMediaAudioFailuresLeaveNothingRecoverable(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
	kept := mp3Of(t, 2000)
	keptUp := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-afail-00", "ref-kept", "audio/mpeg", kept), http.StatusCreated)
	m.faults.reset()
	used, objects := int64(len(kept)), 1
	data := mp3Of(t, 64<<10)

	for i, code := range []media.RejectionCode{
		media.RejectionUnsupportedKind, media.RejectionInvalidMetadata, media.RejectionInputTooLarge, media.RejectionDurationExceeded,
		media.RejectionStreamCountExceeded, media.RejectionDecodeFailed, media.RejectionResourcesExceeded,
	} {
		t.Run("rejected "+string(code), func(t *testing.T) {
			m.faults.set(func(f *mediaFaults) {
				f.inspect = func(context.Context, int64) (media.Inspection, error) {
					return media.Inspection{}, fmt.Errorf("ffprobe stderr /tmp/stage-audio-77 Xing frames 2501: %w", media.Reject(code))
				}
			})
			op, ref := fmt.Sprintf("op-afail-01-%d", i), fmt.Sprintf("ref-rejected-%d", i)
			first := m.uploadAs(alice.signedIn, alice.path, op, ref, "audio/mpeg", data)
			wantMediaError(t, first, http.StatusUnprocessableEntity, "media_rejected", string(code))
			m.faults.reset()
			m.wantNothingLeft(alice, used, objects, ref)
			wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, op, ref, "audio/mpeg", data), http.StatusUnprocessableEntity, "media_rejected", string(code))
			m.wantNothingLeft(alice, used, objects, ref)
			for _, leaked := range []string{"stage-audio-77", "Xing frames"} {
				if strings.Contains(m.http.logs.String(), leaked) || strings.Contains(first.body, leaked) {
					t.Fatalf("the answer or the logs hold the inspector's output %q", leaked)
				}
			}
		})
	}
	t.Run("storage fails", func(t *testing.T) {
		m.faults.set(func(f *mediaFaults) {
			f.failPut = fmt.Errorf("put https://bucket.example.com/assets/x?X-Amz-Signature=decoy")
		})
		answer := m.uploadAs(alice.signedIn, alice.path, "op-afail-02", "ref-failed", "audio/mpeg", data)
		m.faults.reset()
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-failed")
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-afail-02", "ref-failed", "audio/mpeg", data), http.StatusBadGateway, "upload_failed", "")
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
		answer := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-afail-03", "ref-cancelled", false), "audio/mpeg",
			bytes.NewReader(data), int64(len(data)), authOf(alice.signedIn)...)
		m.faults.reset()
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-cancelled")
		wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-afail-03", "ref-cancelled", "audio/mpeg", data), http.StatusBadGateway, "upload_failed", "")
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
		answer := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-afail-04", "ref-streaming", false), "audio/mpeg",
			body, int64(len(data)), authOf(alice.signedIn)...)
		wantMediaError(t, answer, http.StatusBadGateway, "upload_failed", "")
		m.wantNothingLeft(alice, used, objects, "ref-streaming")
	})
	if logs := m.http.logs.String(); strings.Contains(logs, "X-Amz-Signature") || strings.Contains(logs, "=decoy") {
		t.Fatal("the logs hold the signed URL of the storage error")
	}
	wantContent(t, m.content(alice.signedIn, alice.path, "ref-kept"), "audio/mpeg", keptUp.AssetID, kept)
}

// US-014 S10: a ready audio file is served whole, as the format its bytes
// sniff as, to the owner and a moderator of its canvas only. Two tenants
// upload under the same reference ID; each canvas serves only its own
// bytes, a reference of one tenant is not found from the canvas of the
// other exactly like a missing one, another tenant gets the canvas route's
// forbidden, and an anonymous request is unauthorized. Stored bytes that do
// not sniff as MP3 or WAV are an internal error. Neither answers nor logs
// hold a storage key, a signed URL, or a credential.
func TestMediaServesAudioToItsCanvasOnly(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	bob := m.streamer(m.op, "bob001", "bob@example.com")
	_, aliceMod := m.moderatorOf(alice, "alicem", "alicemod@example.com")
	_, bobMod := m.moderatorOf(bob, "bobmod", "bobmod@example.com")
	const ref = "ref-sfx-2b9e"

	m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
	aliceData := mp3Of(t, 3000)
	aliceUp := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-aserve-01", ref, "audio/mpeg", aliceData), http.StatusCreated)
	onlyAlice := mp3Of(t, 700)
	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-aserve-02", "ref-only-alice", "audio/mpeg", onlyAlice), http.StatusCreated)
	m.faults.set(inspectAs(media.KindAudio, "audio/wav"))
	bobData := wavOf(t, 5000)
	bobUp := strictBody[uploadJSON](t, m.uploadAs(bob.signedIn, bob.path, "op-aserve-03", ref, "audio/wav", bobData), http.StatusCreated)
	m.faults.reset()

	served := m.content(alice.signedIn, alice.path, ref)
	wantContent(t, served, "audio/mpeg", aliceUp.AssetID, aliceData)
	wantContent(t, m.content(aliceMod, alice.path, ref), "audio/mpeg", aliceUp.AssetID, aliceData)
	wantContent(t, m.content(bob.signedIn, bob.path, ref), "audio/wav", bobUp.AssetID, bobData)
	wantContent(t, m.content(bobMod, bob.path, ref), "audio/wav", bobUp.AssetID, bobData)

	t.Run("no ranges", func(t *testing.T) {
		answer := m.content(alice.signedIn, alice.path, ref, func(req *http.Request) { req.Header.Set("Range", "bytes=100-199") })
		wantContent(t, answer, "audio/mpeg", aliceUp.AssetID, aliceData)
		if answer.header.Get("Content-Range") != "" || answer.header.Get("Accept-Ranges") != "" {
			t.Fatalf("a Range request answered with range headers %v", answer.header)
		}
	})
	t.Run("HEAD and revalidation", func(t *testing.T) {
		head := m.serveRaw(context.Background(), http.MethodHead, contentPath(alice.path, ref), "", nil, 0, withSession(alice.token))
		if head.status != http.StatusOK || head.body != "" || head.header.Get("Content-Length") != strconv.Itoa(len(aliceData)) ||
			head.header.Get("Content-Type") != "audio/mpeg" || head.header.Get("ETag") != `"`+aliceUp.AssetID+`"` {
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
		}
		swapped := "/api/tenants/" + bob.tenantID + "/canvases/" + alice.canvasID
		wantMediaError(t, m.content(alice.signedIn, swapped, ref), http.StatusForbidden, "forbidden", "")
		wantMediaError(t, m.serveRaw(context.Background(), http.MethodGet, contentPath(alice.path, ref), "", nil, 0), http.StatusUnauthorized, "unauthorized", "")
	})
	t.Run("stored bytes are not of the asset's kind", func(t *testing.T) {
		// An audio file whose bytes sniff as a PNG or as no audio format,
		// and an image whose bytes sniff as MP3, are never served.
		for i, c := range []struct {
			kind      media.Kind
			mediaType string
			data      []byte
		}{
			{media.KindAudio, "audio/mpeg", pngOf(t, 4, 4)},
			{media.KindAudio, "audio/wav", []byte("fLaC\x00\x00\x00\x22 not served")},
			{media.KindImage, "image/png", mp3Of(t, 200)},
		} {
			m.faults.set(inspectAs(c.kind, c.mediaType))
			r := fmt.Sprintf("ref-noise-%d", i)
			strictBody[uploadJSON](t, m.upload(alice.signedIn, alice.path, fmt.Sprintf("op-aserve-04-%d", i), r, false, c.data), http.StatusCreated)
			m.faults.reset()
			wantMediaError(t, m.content(alice.signedIn, alice.path, r), http.StatusInternalServerError, "internal", "")
		}
	})

	line := logLine(m.http.logs.String(), "media content served", served.header.Get(httpx.CorrelationHeader))
	if line == nil || line["tenant_id"] != alice.tenantID || line["canvas_id"] != alice.canvasID || line["asset_id"] != aliceUp.AssetID {
		t.Fatalf("serving log = %v", line)
	}
	logs := m.http.logs.String()
	for _, leaked := range append(m.storageKeys(), ref, "ref-only-alice", alice.token, alice.csrf, bob.token, aliceMod.token, s3test.SecretKey, s3test.AccessKey, "X-Amz-", m.minio.Endpoint) {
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

// US-014 S9, S14 (CTRL-IDEM-01): a declared audio upload retried after the
// client timed out past its commit, or from a new session, answers the same
// status and body with one asset, one control, and one stored file, which
// the reconnected session's canvas still lists; a different payload under
// the same operation ID is a conflict; and once the retention ends the
// operation ID is forgotten.
func TestMediaAudioRetriesHaveOneEffect(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	data := wavOf(t, 9000)
	start := m.clock.Now()

	ctx, cancel := context.WithCancel(context.Background())
	m.faults.set(func(f *mediaFaults) {
		inspectAs(media.KindAudio, "audio/wav")(f)
		f.committed = func(_ context.Context, command media.Command) {
			if _, ok := command.(media.Complete); ok {
				cancel()
			}
		}
	})
	first := m.serveRaw(ctx, http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-aidem-01", "ref-01", false), "audio/wav",
		bytes.NewReader(data), int64(len(data)), authOf(alice.signedIn)...)
	m.faults.reset()
	up := strictBody[uploadJSON](t, first, http.StatusCreated)
	if up.Kind != "audio" || up.ObjectID != up.AssetID || up.Usage != usageFor(9000, 0) {
		t.Fatalf("first answer = %+v", up)
	}
	wantOne := func(t *testing.T, s streamer) {
		t.Helper()
		m.wantUsage(alice, 9000, 0)
		m.wantBucket()
		if n := len(m.minio.Keys(t)); n != 1 {
			t.Fatalf("bucket holds %d objects, want 1", n)
		}
		if objects := m.objects(s); len(objects) != 1 {
			t.Fatalf("canvas objects = %+v, want the one audio control", objects)
		}
		m.wantAudioControl(s, up, "ref-01")
		if n := m.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'create_object'", alice.tenantID); n != 1 {
			t.Fatalf("create_object outbox records = %d, want 1", n)
		}
	}
	wantOne(t, alice)
	m.faults.set(func(f *mediaFaults) {
		f.inspect = func(context.Context, int64) (media.Inspection, error) {
			return media.Inspection{}, media.Reject(media.RejectionDecodeFailed)
		}
	})
	retried := m.uploadAs(alice.signedIn, alice.path, "op-aidem-01", "ref-01", "audio/wav", data)
	reconnected := m.http.signIn("alice@example.com")
	again := m.uploadAs(reconnected, alice.path, "op-aidem-01", "ref-01", "audio/wav", data)
	m.faults.reset()
	for name, s := range map[string]sent{"after the timeout": retried, "after the reconnection": again} {
		if s.status != first.status || s.body != first.body {
			t.Fatalf("retry %s = %d %s, want %d %s", name, s.status, s.body, first.status, first.body)
		}
	}
	// S9: the reconnected session's canvas keeps the control.
	wantOne(t, streamer{signedIn: reconnected, path: alice.path, tenantID: alice.tenantID, canvasID: alice.canvasID})

	wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-aidem-01", "ref-01", "audio/wav", data[:8999]), http.StatusConflict, "conflict", "")
	wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-aidem-01", "ref-02", "audio/wav", data), http.StatusConflict, "conflict", "")
	wantOne(t, alice)

	m.clock.Set(start.Add(postgres.DefaultOperationRetention - time.Microsecond))
	if s := m.uploadAs(alice.signedIn, alice.path, "op-aidem-01", "ref-01", "audio/wav", data); s.body != first.body {
		t.Fatalf("retry before the retention ends = %s, want %s", s.body, first.body)
	}
	m.clock.Set(start.Add(postgres.DefaultOperationRetention))
	m.faults.set(inspectAs(media.KindAudio, "audio/wav"))
	wantMediaError(t, m.uploadAs(alice.signedIn, alice.path, "op-aidem-01", "ref-01", "audio/wav", data), http.StatusConflict, "reference_exists", "")
	m.faults.reset()
	wantOne(t, alice)
}

// US-014 S15 (CTRL-WEB-01): an audio upload with a hostile or absent Origin,
// or a missing or invalid CSRF token, is refused before the domain and the
// storage, whatever audio type and size it declares; with a valid token and
// Origin it is accepted.
func TestMediaAudioUploadChecksOriginAndCSRFFirst(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	limit := media.DefaultLimits().MaxAudioBytes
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
			}{{"audio/mpeg", 4096}, {"audio/wav", 4096}, {"audio/mpeg", limit + 1}, {"audio/flac", 4096}} {
				answer := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-aweb-01", "ref-01", false),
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
	m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
	defer m.faults.reset()
	up := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-aweb-01", "ref-01", "audio/mpeg", mp3Of(t, 4096)), http.StatusCreated)
	if up.Kind != "audio" || up.Usage != usageFor(4096, 0) {
		t.Fatalf("accepted upload = %+v", up)
	}
}

// US-014 S16 (CTRL-RATE-01): audio uploads count against the per-account
// upload limit, which answers 429 with Retry-After before anything is
// reserved or read, recovers after its window, and leaves another streamer
// unaffected.
func TestMediaAudioUploadLimitPerAccount(t *testing.T) {
	limits := httpapi.DefaultLimits
	limits.UploadsPerAccount = httpapi.Rate{Limit: 2, Window: time.Hour}
	m := newMediaEnv(t, limits)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	bob := m.streamer(m.op, "bob001", "bob@example.com")
	m.faults.set(inspectAs(media.KindAudio, "audio/mpeg"))
	defer m.faults.reset()

	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-arate-01", "ref-01", "audio/mpeg", mp3Of(t, 100)), http.StatusCreated)
	strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-arate-02", "ref-02", "audio/mpeg", mp3Of(t, 200)), http.StatusCreated)
	limited := reasonCount(m.http.ingress, ingress.ReasonRateAccount)
	operations := m.count("SELECT count(*) FROM media_operations")
	for i, contentType := range []string{"audio/mpeg", "audio/wav", "audio/flac"} {
		refused := m.serveRaw(context.Background(), http.MethodPost, alice.path+"/media/uploads?"+uploadQuery("op-arate-03", "ref-03", false),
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

	bobUp := strictBody[uploadJSON](t, m.uploadAs(bob.signedIn, bob.path, "op-arate-04", "ref-04", "audio/mpeg", mp3Of(t, 400)), http.StatusCreated)
	if bobUp.Kind != "audio" || bobUp.Usage != usageFor(400, 0) {
		t.Fatalf("bob's upload = %+v", bobUp)
	}
	m.limits.Set(m.limits.Now().Add(time.Hour))
	recovered := strictBody[uploadJSON](t, m.uploadAs(alice.signedIn, alice.path, "op-arate-03", "ref-03", "audio/mpeg", mp3Of(t, 300)), http.StatusCreated)
	if recovered.Kind != "audio" || recovered.Usage != usageFor(600, 0) {
		t.Fatalf("upload after the window = %+v", recovered)
	}
}
