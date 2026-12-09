package server

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

func TestMediaThumbnail(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2000, 1000))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}
	var src bytes.Buffer
	if err := png.Encode(&src, img); err != nil {
		t.Fatal(err)
	}
	thumb, ok := mediaThumbnail(t.Context(), "test-thumb", "image/png", int64(src.Len()), bytes.NewReader(src.Bytes()))
	if !ok {
		t.Fatal("no thumbnail")
	}
	got, _, err := image.Decode(bytes.NewReader(thumb.data))
	if err != nil {
		t.Fatal(err)
	}
	if b := got.Bounds(); b.Dx() != mediaThumbMaxSide || b.Dy() != mediaThumbMaxSide/2 {
		t.Fatalf("thumbnail size %v", b)
	}
	if len(thumb.data) >= src.Len() || thumb.contentType != "image/jpeg" {
		t.Fatalf("thumbnail %d bytes %s from %d", len(thumb.data), thumb.contentType, src.Len())
	}
	if cached, ok := mediaThumbs.get("test-thumb"); !ok || len(cached.data) != len(thumb.data) {
		t.Fatal("thumbnail not cached")
	}

	// Types that are not images are served as the original.
	if _, ok := mediaThumbnail(t.Context(), "video", "video/mp4", 10, bytes.NewReader(nil)); ok {
		t.Fatal("video thumbnailed")
	}
	// A small image is its own thumbnail.
	small := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	small.Set(0, 0, color.NRGBA{A: 0xff})
	var smallPNG bytes.Buffer
	_ = png.Encode(&smallPNG, small)
	if thumb, ok := mediaThumbnail(t.Context(), "small", "image/png", int64(smallPNG.Len()), bytes.NewReader(smallPNG.Bytes())); !ok || !bytes.Equal(thumb.data, smallPNG.Bytes()) {
		t.Fatal("small image changed")
	}
}

// WebP is decodable (golang.org/x/image/webp), so WebP media get thumbnails.
func TestMediaThumbnailWebP(t *testing.T) {
	data, err := os.ReadFile("testdata/gradient-1200x600.webp")
	if err != nil {
		t.Fatal(err)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "webp" || img.Bounds().Dx() != 1200 {
		t.Fatalf("decode webp: %v %q %v", err, format, err)
	}
	thumb, ok := mediaThumbnail(t.Context(), "webp-thumb", "image/webp", int64(len(data)), bytes.NewReader(data))
	if !ok || len(thumb.data) > len(data) {
		t.Fatalf("webp thumbnail: ok=%v %d bytes from %d", ok, len(thumb.data), len(data))
	}
}
