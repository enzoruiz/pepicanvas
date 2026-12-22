package canvas_test

import (
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
)

// US-009 S8 (D1): a size keeps an aspect when either side is the other one
// scaled by the aspect, rounded half up and at least 1.
func TestAspectKeepsSizesDerivedFromEitherSide(t *testing.T) {
	wide := canvas.Aspect{Width: 1920, Height: 1080}
	for _, c := range []struct {
		aspect        canvas.Aspect
		width, height int
		keeps         bool
	}{
		{wide, 1920, 1080, true},
		{wide, 960, 540, true},
		{wide, 100, 56, true},  // 56.25 from the width
		{wide, 101, 57, true},  // 56.8 from the width
		{wide, 98, 55, true},   // 97.8 from the height
		{wide, 100, 57, false}, // neither side derives the other
		{wide, 100, 100, false},
		{wide, 1080, 1920, false},
		{wide, 1, 1, true}, // the height is at least 1
		{wide, 3840, 2160, true},
		{canvas.Aspect{Width: 3, Height: 2}, 5, 3, true},  // 3.33 from the width
		{canvas.Aspect{Width: 3, Height: 2}, 5, 4, false}, // 3.33 or 6 is neither
		{canvas.Aspect{Width: 1, Height: 1000}, 1, 32768, false},
		{canvas.Aspect{Width: 1, Height: 1000}, 1, 1000, true},
		{canvas.Aspect{Width: 1, Height: 1000}, 1, 999, true}, // 0.999 from the height
		{canvas.Aspect{}, 7, 3, true},                         // no aspect keeps any size
	} {
		if got := c.aspect.Keeps(c.width, c.height); got != c.keeps {
			t.Errorf("%+v.Keeps(%d, %d) = %v, want %v", c.aspect, c.width, c.height, got, c.keeps)
		}
	}
}

func TestAspectHeightForKeepsTheAspect(t *testing.T) {
	wide := canvas.Aspect{Width: 1920, Height: 1080}
	for width, want := range map[int]int{1920: 1080, 100: 56, 101: 57, 1: 1, 3840: 2160} {
		if got := wide.HeightFor(width); got != want || !wide.Keeps(width, got) {
			t.Errorf("HeightFor(%d) = %d, want %d", width, got, want)
		}
	}
	if got := (canvas.Aspect{}).HeightFor(100); got != 0 {
		t.Errorf("zero aspect HeightFor = %d, want 0", got)
	}
}

// US-009 S8: every resize is measured against the stored aspect, so a chain
// of small and large sizes never drifts from it.
func TestAspectDoesNotDriftAcrossResizes(t *testing.T) {
	aspect := canvas.Aspect{Width: 1920, Height: 1080}
	if !aspect.Keeps(17, 10) {
		t.Fatal("17x10 should keep 16:9 (9.56 rounds to 10)")
	}
	// 1920x1129 keeps 17x10, but not the stored 16:9.
	if aspect.Keeps(1920, 1129) {
		t.Fatal("1920x1129 drifted from 16:9")
	}
}

func TestCreateObjectAspectRules(t *testing.T) {
	fitted := canvas.Transform{X: 0, Y: 0, Width: 1920, Height: 1080}
	valid := []canvas.CreateObject{
		{Kind: canvas.KindImage, Content: "ref-1", Transform: fitted, Aspect: canvas.Aspect{Width: 3840, Height: 2160}},
		{Kind: canvas.KindVideo, Content: "ref-1", Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}},
		{Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 7, Height: 3}},
	}
	for _, m := range valid {
		if err := canvas.Validate(key, operation, m); err != nil {
			t.Errorf("Validate(%+v) = %v, want nil", m, err)
		}
	}
	invalid := map[string]canvas.CreateObject{
		"size breaks the aspect": {Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 1920, Height: 1000}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}},
		"text with an aspect":    {Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: fitted, Aspect: canvas.Aspect{Width: 1920, Height: 1080}},
		"audio with an aspect":   {Kind: canvas.KindAudio, Content: "ref-1", Transform: fitted, Aspect: canvas.Aspect{Width: 1920, Height: 1080}},
		"half an aspect":         {Kind: canvas.KindImage, Content: "ref-1", Transform: fitted, Aspect: canvas.Aspect{Width: 1920}},
		"aspect beyond the max":  {Kind: canvas.KindImage, Content: "ref-1", Transform: fitted, Aspect: canvas.Aspect{Width: canvas.MaxObjectSize + 1, Height: 1080}},
		"negative aspect":        {Kind: canvas.KindImage, Content: "ref-1", Transform: fitted, Aspect: canvas.Aspect{Width: -1920, Height: -1080}},
	}
	for name, m := range invalid {
		if err := canvas.Validate(key, operation, m); !errors.Is(err, canvas.ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

func TestObjectAspectIsTheGivenOneOrTheCreationSize(t *testing.T) {
	for _, c := range []struct {
		m    canvas.CreateObject
		want canvas.Aspect
	}{
		{canvas.CreateObject{Kind: canvas.KindImage, Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}}, canvas.Aspect{Width: 1920, Height: 1080}},
		{canvas.CreateObject{Kind: canvas.KindVideo, Transform: canvas.Transform{Width: 640, Height: 360}}, canvas.Aspect{Width: 640, Height: 360}},
		{canvas.CreateObject{Kind: canvas.KindText, Transform: canvas.Transform{Width: 640, Height: 360}}, canvas.Aspect{}},
		{canvas.CreateObject{Kind: canvas.KindAudio, Transform: canvas.Transform{Width: 640, Height: 360}}, canvas.Aspect{}},
	} {
		if got := c.m.ObjectAspect(); got != c.want {
			t.Errorf("ObjectAspect(%+v) = %+v, want %+v", c.m, got, c.want)
		}
	}
}

func TestFingerprintCoversTheAspect(t *testing.T) {
	base := canvas.CreateObject{Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 960, Height: 540}}
	withAspect := base
	withAspect.Aspect = canvas.Aspect{Width: 1920, Height: 1080}
	other := base
	other.Aspect = canvas.Aspect{Width: 3840, Height: 2160}
	if canvas.Fingerprint(base) == canvas.Fingerprint(withAspect) || canvas.Fingerprint(withAspect) == canvas.Fingerprint(other) {
		t.Fatal("fingerprints do not tell the aspects apart")
	}
}

// US-009 S5, S8: a transform of an image or video must keep its stored
// aspect, and goes on top; text and audio resize freely.
func TestFoldTransformKeepsTheAspectOfMedia(t *testing.T) {
	base := canvas.Canvas{
		Key: key, Dimensions: canvas.DefaultDimensions, Revision: 1,
		Objects: []canvas.Object{
			{ID: "img", Kind: canvas.KindImage, Content: "ref-1", Transform: canvas.Transform{Width: 960, Height: 540}, Aspect: canvas.Aspect{Width: 1920, Height: 1080}, Z: 1},
			{ID: "txt", Kind: canvas.KindText, Content: "hi", TextSize: 48, Transform: canvas.Transform{Width: 100, Height: 50}, Z: 2},
		},
	}
	kept := canvas.Transform{X: 5, Y: 6, Width: 100, Height: 56, Rotation: 45}
	next, err := canvas.Fold(base, canvas.SetTransform{ObjectID: "img", Transform: kept}, canvas.Result{Revision: 2, ObjectID: "img", Z: 3})
	if err != nil {
		t.Fatalf("Fold(kept aspect) = %v", err)
	}
	if top := next.Objects[1]; top.ID != "img" || top.Transform != kept || top.Z != 3 || top.Aspect != (canvas.Aspect{Width: 1920, Height: 1080}) {
		t.Fatalf("top after transform = %+v", top)
	}
	broken := canvas.Transform{Width: 100, Height: 100}
	if _, err := canvas.Fold(base, canvas.SetTransform{ObjectID: "img", Transform: broken}, canvas.Result{Revision: 2, ObjectID: "img", Z: 3}); !errors.Is(err, canvas.ErrInvalid) {
		t.Fatalf("Fold(broken aspect) = %v, want ErrInvalid", err)
	}
	if _, err := canvas.Fold(base, canvas.SetTransform{ObjectID: "txt", Transform: broken}, canvas.Result{Revision: 2, ObjectID: "txt", Z: 3}); err != nil {
		t.Fatalf("Fold(text resize) = %v", err)
	}

	created, err := canvas.Fold(base, canvas.CreateObject{Kind: canvas.KindVideo, Content: "ref-2", Transform: canvas.Transform{Width: 640, Height: 360}}, canvas.Result{Revision: 2, ObjectID: "vid", Z: 3})
	if err != nil {
		t.Fatalf("Fold(create video) = %v", err)
	}
	if got := created.Objects[2].Aspect; got != (canvas.Aspect{Width: 640, Height: 360}) {
		t.Fatalf("created video aspect = %+v, want its creation size", got)
	}
}

// US-009 S8 (L10): an object Fit places from its natural size keeps that
// size as its aspect, in every area, so an upload's object can always be
// transformed proportionally.
func TestFitKeepsTheNaturalAspect(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 22))
	areas := []canvas.Dimensions{{Width: 1920, Height: 1080}, {Width: 1, Height: 1}, {Width: 32768, Height: 1}, {Width: 1, Height: 32768}}
	for range 20000 {
		w, h := 1+rng.IntN(canvas.MaxObjectSize), 1+rng.IntN(canvas.MaxObjectSize)
		for _, area := range areas {
			placed := canvas.Fit(area, w, h)
			if !(canvas.Aspect{Width: w, Height: h}).Keeps(placed.Width, placed.Height) {
				t.Fatalf("Fit(%v, %d, %d) = %dx%d breaks the aspect", area, w, h, placed.Width, placed.Height)
			}
		}
	}
}

// US-009 S8 (L10): the rounding table shared with the editor's
// transformRules.test.ts.
func TestAspectRoundingTable(t *testing.T) {
	wide, tall := canvas.Aspect{Width: 1920, Height: 1080}, canvas.Aspect{Width: 1080, Height: 1920}
	for _, c := range []struct {
		aspect        canvas.Aspect
		width, height int
		keeps         bool
	}{
		{wide, 2, 1, true},
		{wide, 3, 1, false},
		{wide, 32768, 18432, true},
		{tall, 304, 540, true},
	} {
		if got := c.aspect.Keeps(c.width, c.height); got != c.keeps {
			t.Errorf("%+v.Keeps(%d, %d) = %v, want %v", c.aspect, c.width, c.height, got, c.keeps)
		}
	}
	for _, c := range []struct {
		aspect        canvas.Aspect
		width, height int
	}{{wide, 2, 1}, {wide, 3, 2}, {wide, 32768, 18432}, {tall, 304, 540}} {
		if got := c.aspect.HeightFor(c.width); got != c.height {
			t.Errorf("%+v.HeightFor(%d) = %d, want %d", c.aspect, c.width, got, c.height)
		}
	}
}
