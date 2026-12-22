package canvas_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
)

func createText(content string, size int) canvas.CreateObject {
	return canvas.CreateObject{Kind: canvas.KindText, Content: content, TextSize: size, Transform: transform}
}

func TestTextRulesAcceptInclusiveLimits(t *testing.T) {
	longest := strings.Repeat("é", canvas.MaxTextCharacters) // 500 characters, 1000 bytes
	for name, mutation := range map[string]canvas.Mutation{
		"one character, smallest size":   createText("a", canvas.MinTextSize),
		"500 characters, largest size":   createText(longest, canvas.MaxTextSize),
		"line breaks and inner spaces":   createText("  first\n\n  second  \n", 48),
		"edit to 500 characters":         canvas.SetText{ObjectID: "obj-1", Content: longest, Size: canvas.MinTextSize},
		"edit keeps line breaks":         canvas.SetText{ObjectID: "obj-1", Content: "a\nb\r\nc", Size: canvas.MaxTextSize},
		"media object has no text size":  canvas.CreateObject{Kind: canvas.KindImage, Content: "ref-1", Transform: transform},
		"500 multi-byte characters edit": canvas.SetText{ObjectID: "obj-1", Content: strings.Repeat("😀", 500), Size: 12},
	} {
		t.Run(name, func(t *testing.T) {
			if err := canvas.Validate(key, operation, mutation); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestTextRulesReject(t *testing.T) {
	tooLong := strings.Repeat("a", canvas.MaxTextCharacters+1)
	for name, mutation := range map[string]canvas.Mutation{
		"501 characters":            createText(tooLong, 48),
		"empty":                     createText("", 48),
		"only spaces":               createText("   ", 48),
		"only whitespace and lines": createText(" \n\t\r\n \u00a0", 48),
		"size below minimum":        createText("a", canvas.MinTextSize-1),
		"size above maximum":        createText("a", canvas.MaxTextSize+1),
		"missing size":              createText("a", 0),
		"text with NUL":             createText("a\x00", 48),
		"media with text size":      canvas.CreateObject{Kind: canvas.KindImage, Content: "ref-1", TextSize: 48, Transform: transform},
		"edit 501 characters":       canvas.SetText{ObjectID: "obj-1", Content: tooLong, Size: 48},
		"edit empty":                canvas.SetText{ObjectID: "obj-1", Size: 48},
		"edit only spaces":          canvas.SetText{ObjectID: "obj-1", Content: "\n  \n", Size: 48},
		"edit size below minimum":   canvas.SetText{ObjectID: "obj-1", Content: "a", Size: 11},
		"edit size above maximum":   canvas.SetText{ObjectID: "obj-1", Content: "a", Size: 201},
		"edit missing object":       canvas.SetText{Content: "a", Size: 48},
		"edit not UTF-8":            canvas.SetText{ObjectID: "obj-1", Content: "\xff", Size: 48},
		"nil edit pointer":          (*canvas.SetText)(nil),
		"edit pointer":              &canvas.SetText{ObjectID: "obj-1", Content: "a", Size: 48},
	} {
		t.Run(name, func(t *testing.T) {
			if err := canvas.Validate(key, operation, mutation); !errors.Is(err, canvas.ErrInvalid) {
				t.Fatalf("Validate error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestTextFingerprintCoversContentAndSize(t *testing.T) {
	edit := canvas.SetText{ObjectID: "obj-1", Content: "hello", Size: 48}
	for name, pair := range map[string][2]canvas.Mutation{
		"create size":   {createText("hello", 48), createText("hello", 49)},
		"edit size":     {edit, canvas.SetText{ObjectID: "obj-1", Content: "hello", Size: 49}},
		"edit content":  {edit, canvas.SetText{ObjectID: "obj-1", Content: "hello\n", Size: 48}},
		"edit object":   {edit, canvas.SetText{ObjectID: "obj-2", Content: "hello", Size: 48}},
		"edit or other": {edit, canvas.SetContent{ObjectID: "obj-1", Content: "hello"}},
	} {
		if canvas.Fingerprint(pair[0]) == canvas.Fingerprint(pair[1]) {
			t.Fatalf("%s: different mutations share a fingerprint", name)
		}
	}
	if canvas.Fingerprint(edit) != canvas.Fingerprint(canvas.SetText{ObjectID: "obj-1", Content: "hello", Size: 48}) {
		t.Fatal("equal edits have different fingerprints")
	}
	// Media objects have no text size, so their fingerprint is unchanged by it.
	media := canvas.CreateObject{Kind: canvas.KindImage, Content: "ref-1", Transform: transform}
	want := canvas.Fingerprint(canvas.CreateObject{Kind: canvas.KindImage, Content: "ref-1", Transform: transform})
	if canvas.Fingerprint(media) != want {
		t.Fatal("media fingerprint is not stable")
	}
}

func TestFoldCreatesAndEditsText(t *testing.T) {
	base := foldBase()
	created, err := canvas.Fold(base, createText("hi\nthere", 64), canvas.Result{Revision: 4, ObjectID: "obj-3", Z: 3})
	if err != nil {
		t.Fatalf("Fold create: %v", err)
	}
	want := canvas.Object{ID: "obj-3", Kind: canvas.KindText, Content: "hi\nthere", TextSize: 64, Transform: transform, Z: 3}
	if got := created.Objects[2]; !reflect.DeepEqual(got, want) {
		t.Fatalf("created object = %+v, want %+v", got, want)
	}
	edited, err := canvas.Fold(created, canvas.SetText{ObjectID: "obj-3", Content: "bye\n", Size: 200}, canvas.Result{Revision: 5, ObjectID: "obj-3"})
	if err != nil {
		t.Fatalf("Fold edit: %v", err)
	}
	want.Content, want.TextSize = "bye\n", 200
	if got := edited.Objects[2]; !reflect.DeepEqual(got, want) {
		t.Fatalf("edited object = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(edited.Objects[:2], base.Objects) {
		t.Fatalf("other objects changed: %+v", edited.Objects[:2])
	}
	if _, err := canvas.Fold(base, canvas.SetText{ObjectID: "obj-2", Content: "x", Size: 48}, canvas.Result{Revision: 4, ObjectID: "obj-2"}); !errors.Is(err, canvas.ErrInvalid) {
		t.Fatalf("Fold edit of a video error = %v, want ErrInvalid", err)
	}
	if _, err := canvas.Fold(base, canvas.SetText{ObjectID: "obj-9", Content: "x", Size: 48}, canvas.Result{Revision: 4, ObjectID: "obj-9"}); !errors.Is(err, canvas.ErrInvalid) {
		t.Fatalf("Fold edit of a missing object error = %v, want ErrInvalid", err)
	}
	if _, err := canvas.Fold(base, canvas.SetText{ObjectID: "obj-1", Content: "x", Size: 48}, canvas.Result{Revision: 4, ObjectID: "obj-2"}); !errors.Is(err, canvas.ErrInvalid) {
		t.Fatalf("Fold edit with another object's result error = %v, want ErrInvalid", err)
	}
}
