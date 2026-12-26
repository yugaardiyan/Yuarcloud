package imageproc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func gradient(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x % 256), uint8(y % 256), 128, 255})
		}
	}
	return img
}

func TestSupportedAndOutputMime(t *testing.T) {
	supported := []string{"image/jpeg", "image/png", "image/webp", "image/bmp", "image/tiff", "image/jpeg; charset=binary"}
	for _, m := range supported {
		if !Supported(m) {
			t.Errorf("Supported(%q) = false, want true", m)
		}
	}
	unsupported := []string{"image/gif", "image/svg+xml", "video/mp4", "application/pdf", ""}
	for _, m := range unsupported {
		if Supported(m) {
			t.Errorf("Supported(%q) = true, want false", m)
		}
	}
	if got := OutputMime("image/png"); got != "image/png" {
		t.Errorf("OutputMime(png) = %q, want image/png", got)
	}
	if got := OutputMime("image/jpeg"); got != "image/jpeg" {
		t.Errorf("OutputMime(jpeg) = %q, want image/jpeg", got)
	}
}

func TestNormalizeWidth(t *testing.T) {
	cases := map[int]int{
		0: 0, 10: 0, 63: 0, 64: 64, 2048: 2048, 4096: 4096, 4097: 0, 99999: 0,
	}
	for in, want := range cases {
		if got := NormalizeWidth(in); got != want {
			t.Errorf("NormalizeWidth(%d) = %d, want %d", in, got, want)
		}
	}
}

// A requested width is snapped up to a fixed tier so the cache holds a bounded
// set of sizes per image instead of one file per requested width.
func TestClosestWidthSnapsUpToTier(t *testing.T) {
	cases := map[int]int{
		64: 64, 65: 128, 128: 128, 129: 256, 256: 256, 257: 512,
		1000: 1024, 1025: 1536, 1536: 1536, 1537: 2048, 2048: 2048, 2049: 4096, 4096: 4096,
	}
	for in, want := range cases {
		if got := ClosestWidth(in); got != want {
			t.Errorf("ClosestWidth(%d) = %d, want %d", in, got, want)
		}
	}
}

// A preview is smaller than its source and, for a JPEG source, is a JPEG.
func TestRenderDownscales(t *testing.T) {
	var src bytes.Buffer
	if err := jpeg.Encode(&src, gradient(800, 600), nil); err != nil {
		t.Fatalf("encode source: %v", err)
	}

	r := NewRenderer(2)
	out, mime, err := r.Render(bytes.NewReader(src.Bytes()), "image/jpeg", 64)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("mime = %q, want image/jpeg", mime)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if cfg.Width > 64 || cfg.Height > 64 {
		t.Fatalf("preview is %dx%d, want both <= 64", cfg.Width, cfg.Height)
	}
	if cfg.Width == 0 || cfg.Height == 0 {
		t.Fatalf("preview has zero dimension: %dx%d", cfg.Width, cfg.Height)
	}
	if len(out) >= src.Len() {
		t.Fatalf("preview (%d bytes) is not smaller than source (%d bytes)", len(out), src.Len())
	}
}

// A PNG source keeps its alpha channel and stays a PNG.
func TestRenderKeepsPNG(t *testing.T) {
	var src bytes.Buffer
	if err := png.Encode(&src, gradient(400, 400)); err != nil {
		t.Fatalf("encode source: %v", err)
	}
	out, mime, err := NewRenderer(1).Render(bytes.NewReader(src.Bytes()), "image/png", 128)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if mime != "image/png" {
		t.Fatalf("mime = %q, want image/png", mime)
	}
	if _, format, err := image.Decode(bytes.NewReader(out)); err != nil || format != "png" {
		t.Fatalf("decoded preview format = %q, err = %v", format, err)
	}
}

// An image already smaller than the target is not bloated up to it.
func TestRenderDoesNotEnlarge(t *testing.T) {
	var src bytes.Buffer
	if err := jpeg.Encode(&src, gradient(120, 90), nil); err != nil {
		t.Fatalf("encode source: %v", err)
	}
	out, _, err := NewRenderer(1).Render(bytes.NewReader(src.Bytes()), "image/jpeg", 2048)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if cfg.Width != 120 || cfg.Height != 90 {
		t.Fatalf("preview resized a small image to %dx%d", cfg.Width, cfg.Height)
	}
}

func TestRenderRejectsUnsupported(t *testing.T) {
	if _, _, err := NewRenderer(1).Render(bytes.NewReader(nil), "image/gif", 128); err == nil {
		t.Fatal("expected an error for image/gif")
	}
}

// The per-side cap alone still lets through a large landscape frame; the pixel
// cap is what actually bounds decoded memory.
func TestTooLarge(t *testing.T) {
	cases := []struct {
		w, h int
		want bool
	}{
		{100, 100, false},
		{0, 0, false},
		{12001, 10, true},    // per-side cap
		{10, 12001, true},    // per-side cap
		{12000, 9000, true},  // 108 MP: passes per-side, fails pixels
		{12000, 12000, true}, // 144 MP
		{8000, 8000, false},  // exactly 64 MP
		{8001, 8000, true},   // just over 64 MP
		{8192, 6144, false},  // a 50 MP phone photo still fits
	}
	for _, c := range cases {
		if got := tooLarge(c.w, c.h); got != c.want {
			t.Errorf("tooLarge(%d, %d) = %v, want %v", c.w, c.h, got, c.want)
		}
	}
}

// Exercise the guard through Render, not just the helper. DecodeConfig reads
// only the PNG header, so this never allocates the 432 MB the image claims.
func TestRenderRejectsTooManyPixels(t *testing.T) {
	_, _, err := NewRenderer(1).Render(bytes.NewReader(pngHeader(12000, 9000)), "image/png", 128)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Render(108 MP) error = %v, want ErrTooLarge", err)
	}
}

// pngHeader builds just enough of a PNG for image.DecodeConfig to read the
// dimensions: the signature and a valid IHDR chunk, with no image data.
func pngHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})

	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // colour type: truecolour
	// compression, filter, interlace all 0, already zeroed.

	const chunkType = "IHDR"
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.WriteString(chunkType)
	buf.Write(ihdr)
	crc := crc32.NewIEEE()
	crc.Write([]byte(chunkType))
	crc.Write(ihdr)
	_ = binary.Write(&buf, binary.BigEndian, crc.Sum32())
	return buf.Bytes()
}
