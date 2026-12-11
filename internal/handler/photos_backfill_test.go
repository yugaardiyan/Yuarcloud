package handler

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/scope"
)

// exifApp1 builds a JPEG APP1 segment whose ExifIFD carries a DateTimeOriginal.
// The layout mirrors what a camera writes: IFD0 points at the ExifIFD, which
// holds the one tag we read. Offsets are little-endian.
func exifApp1(ascii string) []byte {
	buf := make([]byte, 64)
	copy(buf[0:2], "II")
	binary.LittleEndian.PutUint16(buf[2:4], 42)
	binary.LittleEndian.PutUint32(buf[4:8], 8)
	// IFD0: one entry, the ExifIFD pointer at offset 26.
	binary.LittleEndian.PutUint16(buf[8:10], 1)
	binary.LittleEndian.PutUint16(buf[10:12], 0x8769)
	binary.LittleEndian.PutUint16(buf[12:14], 4)
	binary.LittleEndian.PutUint32(buf[14:18], 1)
	binary.LittleEndian.PutUint32(buf[18:22], 26)
	// ExifIFD at 26: one entry, the string at offset 44.
	binary.LittleEndian.PutUint16(buf[26:28], 1)
	binary.LittleEndian.PutUint16(buf[28:30], 0x9003)
	binary.LittleEndian.PutUint16(buf[30:32], 2)
	binary.LittleEndian.PutUint32(buf[32:36], 20)
	binary.LittleEndian.PutUint32(buf[36:40], 44)
	copy(buf[44:], ascii+"\x00")

	payload := append([]byte("Exif\x00\x00"), buf...)
	seg := make([]byte, 4)
	seg[0], seg[1] = 0xff, 0xe1
	binary.BigEndian.PutUint16(seg[2:4], uint16(len(payload)+2))
	return append(seg, payload...)
}

// writeExifJPEG writes a real, decodable JPEG whose bytes carry a capture date.
func writeExifJPEG(t *testing.T, dir, name, ascii string) {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 48, 32)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	jpg := buf.Bytes()
	out := append([]byte{}, jpg[:2]...)
	out = append(out, exifApp1(ascii)...)
	out = append(out, jpg[2:]...)
	if err := os.WriteFile(filepath.Join(dir, name), out, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// The backfill reads only the formats the EXIF reader understands, dates the
// ones it can, and remembers the ones it cannot so a later pass skips them.
func TestTakenAtBackfillDatesExistingPhotos(t *testing.T) {
	h, db, _, root, userID := adoptionTestHarness(t)

	writeExifJPEG(t, root, "dated.jpg", "2019:03:04 05:06:07")
	writeTestJPEG(t, root, "plain.jpg", 32, 32)

	rows := []model.File{
		{ID: uuid.New(), UserID: userID, Name: "dated.jpg", Path: "dated.jpg", MimeType: "image/jpeg"},
		{ID: uuid.New(), UserID: userID, Name: "plain.jpg", Path: "plain.jpg", MimeType: "image/jpeg"},
		{ID: uuid.New(), UserID: userID, Name: "shot.png", Path: "shot.png", MimeType: "image/png"},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	h.runTakenAtBackfill(scope.Scope{}, 0)

	var dated model.File
	if err := db.First(&dated, "id = ?", rows[0].ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if dated.TakenAt == nil {
		t.Fatal("a photo with EXIF was not backfilled")
	}
	want := time.Date(2019, 3, 4, 5, 6, 7, 0, time.Local)
	if !dated.TakenAt.Equal(want) {
		t.Fatalf("taken_at = %s, want %s", dated.TakenAt, want)
	}

	attempted := func(id uuid.UUID) bool {
		h.photosBackfill.mu.Lock()
		defer h.photosBackfill.mu.Unlock()
		_, ok := h.photosBackfill.attempted[id]
		return ok
	}
	if !attempted(rows[1].ID) {
		t.Fatal("a JPEG with no EXIF was not marked as attempted")
	}
	if attempted(rows[2].ID) {
		t.Fatal("a format the EXIF reader cannot read was queued for the backfill")
	}
}

// A dated file is not read twice: once taken_at is set the row leaves the
// backfill's worklist.
func TestTakenAtBackfillSkipsDatedFiles(t *testing.T) {
	h, db, _, root, userID := adoptionTestHarness(t)
	writeExifJPEG(t, root, "dated.jpg", "2019:03:04 05:06:07")

	row := model.File{ID: uuid.New(), UserID: userID, Name: "dated.jpg", Path: "dated.jpg", MimeType: "image/jpeg"}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	h.runTakenAtBackfill(scope.Scope{}, 0)

	h.photosBackfill.mu.Lock()
	_, tried := h.photosBackfill.attempted[row.ID]
	h.photosBackfill.mu.Unlock()
	if !tried {
		t.Fatal("the first pass did not attempt the dated file")
	}

	// Remove it from the attempted set, clear the date, and confirm a fresh
	// pass still does nothing to a row that already has taken_at set.
	if err := db.Model(&model.File{}).Where("id = ?", row.ID).
		Update("taken_at", time.Now()).Error; err != nil {
		t.Fatalf("seed taken_at: %v", err)
	}
	h.photosBackfill.mu.Lock()
	delete(h.photosBackfill.attempted, row.ID)
	h.photosBackfill.offset = 0
	h.photosBackfill.mu.Unlock()

	h.runTakenAtBackfill(scope.Scope{}, 0)

	attempted := func() bool {
		h.photosBackfill.mu.Lock()
		defer h.photosBackfill.mu.Unlock()
		_, ok := h.photosBackfill.attempted[row.ID]
		return ok
	}
	if attempted() {
		t.Fatal("a file that already had a date was read again")
	}
}
