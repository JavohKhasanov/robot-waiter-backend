package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // decoders register themselves
	"io"
	"os"
	"path"
	"path/filepath"

	"github.com/google/uuid"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// MaxUploadBytes bounds an uploaded photo; phone pictures fit.
	MaxUploadBytes = 12 << 20
	// FullWidth is the stored size, enough for the dish dialog on a 1920px
	// screen.
	FullWidth = 1600
	// maxPixels refuses images that would take too much memory to decode.
	maxPixels   = 50_000_000
	jpegQuality = 85
)

// ErrNotImage is returned for files that are not a JPEG, PNG or WebP image.
var ErrNotImage = errors.New("media: not a JPEG, PNG or WebP image")

// SaveDishImage stores an uploaded photo the way the guest screen shows
// it: cropped around the centre to 4:3, at most FullWidth wide, plus the
// ThumbWidth thumbnail. It returns the path relative to dir, e.g.
// "dishes/0192….jpg".
func SaveDishImage(dir string, r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxUploadBytes+1))
	if err != nil {
		return "", fmt.Errorf("media: read upload: %w", err)
	}
	if len(data) > MaxUploadBytes {
		return "", fmt.Errorf("media: image is larger than %d MB", MaxUploadBytes>>20)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", ErrNotImage
	}
	if cfg.Width*cfg.Height > maxPixels {
		return "", fmt.Errorf("media: image is too large (%dx%d)", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", ErrNotImage
	}
	crop := cropTo(src.Bounds(), 4, 3)

	rel := path.Join("dishes", uuid.Must(uuid.NewV7()).String()+".jpg")
	if err := os.MkdirAll(filepath.Join(dir, "dishes"), 0o755); err != nil {
		return "", fmt.Errorf("media: %w", err)
	}
	for _, v := range []struct {
		rel   string
		width int
	}{{rel, FullWidth}, {ThumbPath(rel), ThumbWidth}} {
		if err := writeJPEG(filepath.Join(dir, filepath.FromSlash(v.rel)), src, crop, v.width); err != nil {
			_ = Remove(dir, rel) // leave no half-written pair
			return "", err
		}
	}
	return rel, nil
}

// Remove deletes a stored image and its thumbnail. Missing files are fine.
func Remove(dir, rel string) error {
	if rel == "" {
		return nil
	}
	var errs []error
	for _, p := range []string{rel, ThumbPath(rel)} {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(p))); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// cropTo returns the largest centred rectangle of b with aspect w:h.
func cropTo(b image.Rectangle, w, h int) image.Rectangle {
	cw, ch := b.Dx(), b.Dy()
	if cw*h > ch*w {
		cw = ch * w / h
	} else {
		ch = cw * h / w
	}
	x0 := b.Min.X + (b.Dx()-cw)/2
	y0 := b.Min.Y + (b.Dy()-ch)/2
	return image.Rect(x0, y0, x0+cw, y0+ch)
}

func writeJPEG(file string, src image.Image, crop image.Rectangle, width int) error {
	width = min(width, crop.Dx()) // never upscale
	height := width * crop.Dy() / crop.Dx()
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)

	f, err := os.CreateTemp(filepath.Dir(file), ".upload-*")
	if err != nil {
		return fmt.Errorf("media: %w", err)
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := jpeg.Encode(f, dst, &jpeg.Options{Quality: jpegQuality}); err != nil {
		f.Close()
		return fmt.Errorf("media: encode: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("media: %w", err)
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return fmt.Errorf("media: %w", err)
	}
	return os.Rename(f.Name(), file)
}
