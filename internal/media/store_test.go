package media

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveDishImageCropsAndThumbs(t *testing.T) {
	dir := t.TempDir()
	src := image.NewRGBA(image.Rect(0, 0, 2000, 800)) // wide panorama
	for x := 0; x < 2000; x++ {
		for y := 0; y < 800; y++ {
			src.Set(x, y, color.RGBA{uint8(x), uint8(y), 90, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	rel, err := SaveDishImage(dir, &buf)
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]image.Point{rel: {1066, 800}, ThumbPath(rel): {640, 480}} {
		f, err := os.Open(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := img.Bounds().Size(); got != want {
			t.Errorf("%s is %v, want %v (4:3, never upscaled)", file, got, want)
		}
	}
	if err := Remove(dir, rel); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "dishes")); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestSaveDishImageRefusesOtherFiles(t *testing.T) {
	if _, err := SaveDishImage(t.TempDir(), strings.NewReader("%PDF-1.7 not an image")); err != ErrNotImage {
		t.Fatalf("err = %v, want ErrNotImage", err)
	}
}
