package imageproc

import (
	"encoding/binary"
	"testing"
	"time"
)

// buildExifTIFF lays out a minimal little-endian TIFF with an IFD0 DateTime and
// an ExifIFD DateTimeOriginal, mirroring the shape a camera writes. The two
// timestamps differ on purpose so the preference order is observable.
func buildExifTIFF() []byte {
	const (
		ifd0    = 8
		exifIFD = 58
		dateAt  = 38
		origAt  = 76
	)
	b := make([]byte, 96)

	copy(b[0:2], "II")
	binary.LittleEndian.PutUint16(b[2:4], 42)
	binary.LittleEndian.PutUint32(b[4:8], ifd0)

	// IFD0: two entries then a zero next-IFD offset.
	binary.LittleEndian.PutUint16(b[ifd0:], 2)
	putEntry(b, ifd0+2, 0x0132, 2, 20, dateAt)  // DateTime
	putEntry(b, ifd0+14, 0x8769, 4, 1, exifIFD) // ExifIFD pointer

	copy(b[dateAt:], "2020:01:02 03:04:05\x00")

	// ExifIFD: one entry then a zero next-IFD offset.
	binary.LittleEndian.PutUint16(b[exifIFD:], 1)
	putEntry(b, exifIFD+2, 0x9003, 2, 20, origAt) // DateTimeOriginal

	copy(b[origAt:], "2021:06:07 08:09:10\x00")

	return b
}

func putEntry(b []byte, at int, tag, typ uint16, count, val uint32) {
	binary.LittleEndian.PutUint16(b[at:], tag)
	binary.LittleEndian.PutUint16(b[at+2:], typ)
	binary.LittleEndian.PutUint32(b[at+4:], count)
	binary.LittleEndian.PutUint32(b[at+8:], val)
}

func wrapJPEG(tiff []byte) []byte {
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := make([]byte, 0, 4+len(payload))
	seg = append(seg, 0xFF, 0xE1, 0, 0)
	binary.BigEndian.PutUint16(seg[2:4], uint16(2+len(payload)))
	seg = append(seg, payload...)
	// Start of image, the APP1 segment, then start of scan to stop the walk.
	out := append([]byte{0xFF, 0xD8}, seg...)
	return append(out, 0xFF, 0xDA, 0, 2)
}

func TestTakenAtPrefersDateTimeOriginal(t *testing.T) {
	tiff := buildExifTIFF()

	for name, raw := range map[string][]byte{"tiff": tiff, "jpeg": wrapJPEG(tiff)} {
		got, ok := TakenAt(raw)
		if !ok {
			t.Fatalf("%s: no timestamp found", name)
		}
		want := time.Date(2021, 6, 7, 8, 9, 10, 0, time.Local)
		if !got.Equal(want) {
			t.Fatalf("%s: got %s, want %s", name, got, want)
		}
	}
}

func TestTakenAtFallsBackToDateTime(t *testing.T) {
	// Drop the ExifIFD pointer so only IFD0's DateTime is reachable.
	tiff := buildExifTIFF()
	binary.LittleEndian.PutUint32(tiff[8+14+8:], 0)

	got, ok := TakenAt(tiff)
	if !ok {
		t.Fatal("no timestamp found")
	}
	want := time.Date(2020, 1, 2, 3, 4, 5, 0, time.Local)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestTakenAtReportsNoTimestamp(t *testing.T) {
	// A JPEG with no APP1 at all, and a truncated TIFF header.
	if _, ok := TakenAt([]byte{0xFF, 0xD8, 0xFF, 0xDA, 0, 2}); ok {
		t.Fatal("found a timestamp in a JPEG with no EXIF")
	}
	if _, ok := TakenAt([]byte("II\x2a\x00\x08\x00")); ok {
		t.Fatal("found a timestamp in a truncated TIFF")
	}
	if _, ok := TakenAt(nil); ok {
		t.Fatal("found a timestamp in empty input")
	}
}
