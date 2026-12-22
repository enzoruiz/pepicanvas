// Package canvas defines the persistent canvas model, its invariants, and the
// storage port. Every mutation is validated here before any adapter runs it.
package canvas

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// Errors returned by Validate and by Store implementations.
var (
	// ErrInvalid reports a mutation rejected before it reaches storage.
	ErrInvalid = errors.New("canvas: invalid mutation")
	// ErrNotFound reports a missing canvas or object. It never says whether
	// the resource exists in another tenant.
	ErrNotFound = errors.New("canvas: not found")
	// ErrOperationConflict reports an operation ID reused for a different
	// mutation. A new intent requires a new operation ID.
	ErrOperationConflict = errors.New("canvas: operation id reused with a different mutation")
	// ErrInactive reports a new mutation of a canvas whose tenant has no
	// active subscription. Nothing is written.
	ErrInactive = errors.New("canvas: subscription inactive")
)

// Bounds of the persistent model.
const (
	MinWidth  = 320
	MinHeight = 180
	MaxWidth  = 3840
	MaxHeight = 2160

	MaxIdentifierBytes = 128
	MaxContentBytes    = 4096
	// MaxObjectSize and MaxCoordinate keep objects representable; objects
	// may still lie partly or fully outside the canvas area.
	MaxObjectSize = 32768
	MaxCoordinate = 32768

	// Text objects have a whole font size in pixels and up to
	// MaxTextCharacters Unicode code points. Their style is otherwise fixed.
	MinTextSize       = 12
	MaxTextSize       = 200
	MaxTextCharacters = 500
)

// DefaultDimensions is the size of a newly created canvas.
var DefaultDimensions = Dimensions{Width: 1920, Height: 1080}

// Key identifies one canvas inside one tenant.
type Key struct {
	TenantID string
	CanvasID string
}

// Dimensions is the canvas area in whole pixels.
type Dimensions struct {
	Width  int
	Height int
}

// Kind identifies the content an object renders.
type Kind string

const (
	KindText  Kind = "text"
	KindImage Kind = "image"
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
)

// Transform places an object in canvas pixels. Rotation is in degrees within
// [0, 360).
type Transform struct {
	X        int
	Y        int
	Width    int
	Height   int
	Rotation float64
}

// Object is one committed canvas object. A higher Z renders above a lower one.
// TextSize is the font size of a text object and zero for every other kind.
// Aspect is the aspect an image or video object keeps through every resize
// and zero for every other kind.
type Object struct {
	ID        string
	Kind      Kind
	Content   string
	TextSize  int
	Transform Transform
	Aspect    Aspect
	Z         int64
}

// Canvas is the committed state of one canvas. Objects are ordered by Z,
// bottom first. Revision counts committed mutations.
type Canvas struct {
	Key        Key
	Dimensions Dimensions
	Revision   int64
	Objects    []Object
}

// Operation identifies one client intent. Retrying the same mutation with the
// same ID returns the original result without a second effect.
type Operation struct {
	ID            string
	CorrelationID string
}

// Mutation is one durable change applied atomically to a canvas.
type Mutation interface {
	validate() error
	// fields lists the mutation kind and every field, in a fixed order.
	fields() [][]byte
}

// SetDimensions resizes the canvas without moving, resizing, or reordering objects.
type SetDimensions struct {
	Dimensions Dimensions
}

// CreateObject adds an object above every existing object. TextSize is
// required for a text object and must be zero for every other kind. Aspect
// is optional for an image or video object, whose transform must keep it,
// and must be zero for every other kind; see ObjectAspect.
type CreateObject struct {
	Kind      Kind
	Content   string
	TextSize  int
	Transform Transform
	Aspect    Aspect
}

// ObjectAspect returns the aspect the created object keeps: Aspect when set,
// otherwise the creation size for an image or video object, and zero for
// every other kind.
func (m CreateObject) ObjectAspect() Aspect {
	if !m.Kind.keepsAspect() {
		return Aspect{}
	}
	if m.Aspect != (Aspect{}) {
		return m.Aspect
	}
	return Aspect{Width: m.Transform.Width, Height: m.Transform.Height}
}

// SetContent replaces the content of an object without changing its order.
type SetContent struct {
	ObjectID string
	Content  string
}

// SetText replaces the content and font size of a text object without
// changing its place or order.
type SetText struct {
	ObjectID string
	Content  string
	Size     int
}

// SetTransform places an object and moves it above every other object. The
// size of an image or video object must keep its Aspect.
type SetTransform struct {
	ObjectID  string
	Transform Transform
}

// DeleteObject removes an object permanently.
type DeleteObject struct {
	ObjectID string
}

// Result is the committed outcome of one mutation. ObjectID and Z are set for
// object mutations; Z is zero for SetContent, SetText and DeleteObject.
type Result struct {
	Revision int64
	ObjectID string
	Z        int64
}

// Fingerprint identifies the intent of a mutation, so a retry under the same
// operation ID can be told apart from a different mutation. The operation and
// its correlation ID are excluded, so a retry over a new connection stays
// equivalent.
func Fingerprint(mutation Mutation) [sha256.Size]byte {
	hash := sha256.New()
	for _, part := range mutation.fields() {
		_ = binary.Write(hash, binary.BigEndian, uint64(len(part)))
		hash.Write(part)
	}
	var sum [sha256.Size]byte
	hash.Sum(sum[:0])
	return sum
}

// Store persists canvases. Each Apply commits in a single transaction or not at all.
type Store interface {
	// Create makes the canvas with DefaultDimensions, or returns the existing one.
	Create(ctx context.Context, key Key) (Canvas, error)
	// Load returns the committed canvas state.
	Load(ctx context.Context, key Key) (Canvas, error)
	// Apply validates and commits one mutation.
	Apply(ctx context.Context, key Key, operation Operation, mutation Mutation) (Result, error)
}

// ValidateKey checks a canvas key.
func ValidateKey(key Key) error {
	if err := validateIdentifier("tenant", key.TenantID); err != nil {
		return err
	}
	return validateIdentifier("canvas", key.CanvasID)
}

// Validate checks a mutation and its identity before it reaches storage.
func Validate(key Key, operation Operation, mutation Mutation) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if err := validateIdentifier("operation", operation.ID); err != nil {
		return err
	}
	if operation.CorrelationID != "" {
		if err := validateIdentifier("correlation", operation.CorrelationID); err != nil {
			return err
		}
	}
	if mutation == nil {
		return fmt.Errorf("%w: missing mutation", ErrInvalid)
	}
	// Only the value forms are mutations; a pointer could be nil, and its
	// fingerprint would match the value form under a used operation ID.
	switch mutation.(type) {
	case SetDimensions, CreateObject, SetContent, SetText, SetTransform, DeleteObject:
	default:
		return fmt.Errorf("%w: unsupported mutation %T", ErrInvalid, mutation)
	}
	return mutation.validate()
}

func (m SetDimensions) validate() error {
	d := m.Dimensions
	if d.Width < MinWidth || d.Width > MaxWidth || d.Height < MinHeight || d.Height > MaxHeight {
		return fmt.Errorf("%w: dimensions must be within %dx%d and %dx%d", ErrInvalid, MinWidth, MinHeight, MaxWidth, MaxHeight)
	}
	return nil
}

func (m CreateObject) validate() error {
	switch m.Kind {
	case KindText, KindImage, KindVideo, KindAudio:
	default:
		return fmt.Errorf("%w: unknown object kind", ErrInvalid)
	}
	if m.Kind == KindText {
		if err := validateText(m.Content, m.TextSize); err != nil {
			return err
		}
	} else if m.TextSize != 0 {
		return fmt.Errorf("%w: only text objects have a text size", ErrInvalid)
	}
	if err := validateContent(m.Content); err != nil {
		return err
	}
	if err := m.Transform.validate(); err != nil {
		return err
	}
	if m.Aspect != (Aspect{}) {
		if !m.Kind.keepsAspect() {
			return fmt.Errorf("%w: only image and video objects have an aspect", ErrInvalid)
		}
		if err := m.Aspect.validate(); err != nil {
			return err
		}
	}
	return KeepsAspect(m.ObjectAspect(), m.Transform)
}

func (m SetText) validate() error {
	if err := validateIdentifier("object", m.ObjectID); err != nil {
		return err
	}
	if err := validateText(m.Content, m.Size); err != nil {
		return err
	}
	return validateContent(m.Content)
}

func (m SetContent) validate() error {
	if err := validateIdentifier("object", m.ObjectID); err != nil {
		return err
	}
	return validateContent(m.Content)
}

func (m SetTransform) validate() error {
	if err := validateIdentifier("object", m.ObjectID); err != nil {
		return err
	}
	return m.Transform.validate()
}

func (m DeleteObject) validate() error {
	return validateIdentifier("object", m.ObjectID)
}

func (m SetDimensions) fields() [][]byte {
	return [][]byte{[]byte("set_dimensions"), intField(m.Dimensions.Width), intField(m.Dimensions.Height)}
}

func (m CreateObject) fields() [][]byte {
	fields := append([][]byte{[]byte("create_object"), []byte(m.Kind), []byte(m.Content)}, m.Transform.fields()...)
	// Only text has a size; leaving it out otherwise keeps the fingerprints
	// of media objects retained before text sizes existed. The same holds
	// for an aspect left to the creation size.
	if m.TextSize != 0 {
		fields = append(fields, intField(m.TextSize))
	}
	if m.Aspect != (Aspect{}) {
		fields = append(fields, []byte("aspect"), intField(m.Aspect.Width), intField(m.Aspect.Height))
	}
	return fields
}

func (m SetText) fields() [][]byte {
	return [][]byte{[]byte("set_text"), []byte(m.ObjectID), []byte(m.Content), intField(m.Size)}
}

func (m SetContent) fields() [][]byte {
	return [][]byte{[]byte("set_content"), []byte(m.ObjectID), []byte(m.Content)}
}

func (m SetTransform) fields() [][]byte {
	return append([][]byte{[]byte("set_transform"), []byte(m.ObjectID)}, m.Transform.fields()...)
}

func (m DeleteObject) fields() [][]byte {
	return [][]byte{[]byte("delete_object"), []byte(m.ObjectID)}
}

func (t Transform) fields() [][]byte {
	return [][]byte{
		intField(t.X), intField(t.Y), intField(t.Width), intField(t.Height),
		binary.BigEndian.AppendUint64(nil, math.Float64bits(t.Rotation+0)), // +0 folds -0 into 0
	}
}

func intField(value int) []byte {
	return binary.BigEndian.AppendUint64(nil, uint64(int64(value)))
}

func (t Transform) validate() error {
	if t.Width < 1 || t.Width > MaxObjectSize || t.Height < 1 || t.Height > MaxObjectSize {
		return fmt.Errorf("%w: object size must be within 1 and %d", ErrInvalid, MaxObjectSize)
	}
	if t.X < -MaxCoordinate || t.X > MaxCoordinate || t.Y < -MaxCoordinate || t.Y > MaxCoordinate {
		return fmt.Errorf("%w: object position must be within ±%d", ErrInvalid, MaxCoordinate)
	}
	if math.IsNaN(t.Rotation) || t.Rotation < 0 || t.Rotation >= 360 {
		return fmt.Errorf("%w: rotation must be within [0, 360)", ErrInvalid)
	}
	return nil
}

func validateContent(content string) error {
	if content == "" || len(content) > MaxContentBytes {
		return fmt.Errorf("%w: content must have 1 to %d bytes", ErrInvalid, MaxContentBytes)
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return fmt.Errorf("%w: content must be UTF-8 without NUL", ErrInvalid)
	}
	return nil
}

// validateText applies the text rules: a size within MinTextSize and
// MaxTextSize, and 1 to MaxTextCharacters code points that are not all
// white space. Line breaks are kept as written.
func validateText(content string, size int) error {
	if size < MinTextSize || size > MaxTextSize {
		return fmt.Errorf("%w: text size must be within %d and %d", ErrInvalid, MinTextSize, MaxTextSize)
	}
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("%w: text must not be empty or only white space", ErrInvalid)
	}
	if utf8.RuneCountInString(content) > MaxTextCharacters {
		return fmt.Errorf("%w: text must have at most %d characters", ErrInvalid, MaxTextCharacters)
	}
	return nil
}

// validateIdentifier accepts bounded printable ASCII without spaces.
func validateIdentifier(name, value string) error {
	if value == "" || len(value) > MaxIdentifierBytes {
		return fmt.Errorf("%w: %s identifier must have 1 to %d bytes", ErrInvalid, name, MaxIdentifierBytes)
	}
	for i := 0; i < len(value); i++ {
		if value[i] <= ' ' || value[i] > '~' {
			return fmt.Errorf("%w: malformed %s identifier", ErrInvalid, name)
		}
	}
	return nil
}
