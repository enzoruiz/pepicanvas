package canvas

import "fmt"

// Aspect is the width to height ratio an image or video object keeps
// through every resize (US-009): the natural size of its media, or its size
// when it was created. The zero Aspect keeps any size.
type Aspect struct {
	Width  int
	Height int
}

// keepsAspect reports whether objects of kind keep an aspect.
func (k Kind) keepsAspect() bool {
	return k == KindImage || k == KindVideo
}

// Keeps reports whether width x height keeps the aspect: one side is the
// other scaled by the aspect, rounded half up as Fit rounds and at least 1.
// Each size is measured against the aspect itself, never against the size
// before it, so resizing never drifts. The zero Aspect keeps every size.
func (a Aspect) Keeps(width, height int) bool {
	if a == (Aspect{}) {
		return true
	}
	return height == a.HeightFor(width) || width == max(scale(height, a.Width, a.Height), 1)
}

// HeightFor returns the height that keeps the aspect at width, rounded half
// up and at least 1, or 0 for the zero Aspect.
func (a Aspect) HeightFor(width int) int {
	if a == (Aspect{}) {
		return 0
	}
	return max(scale(width, a.Height, a.Width), 1)
}

func (a Aspect) validate() error {
	if a.Width < 1 || a.Width > MaxObjectSize || a.Height < 1 || a.Height > MaxObjectSize {
		return fmt.Errorf("%w: aspect must be within 1 and %d", ErrInvalid, MaxObjectSize)
	}
	return nil
}

// KeepsAspect returns ErrInvalid when the size of t breaks aspect, so an
// image or video object is never stretched.
func KeepsAspect(aspect Aspect, t Transform) error {
	if !aspect.Keeps(t.Width, t.Height) {
		return fmt.Errorf("%w: size must keep the object's aspect", ErrInvalid)
	}
	return nil
}
