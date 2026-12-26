package imageproc

import (
	"bytes"
	"encoding/binary"
	"time"
)

// TakenAt reads an image's capture time from its EXIF, preferring
// DateTimeOriginal and falling back to DateTimeDigitized then DateTime.
//
// It is deliberately small: the photo timeline only needs the date a picture
// was taken, so this walks the two IFDs that carry that one tag and nothing
// else. JPEG (an APP1 segment) and TIFF (the same structure, unwrapped) are
// both handled, which is where the tag lives in practice.
//
// EXIF stores no timezone. The value is treated as local wall-clock, so a photo
// stays on the calendar day its camera showed rather than shifting by the
// server's offset. The bool reports whether a usable timestamp was found.
func TakenAt(raw []byte) (time.Time, bool) {
	tiff := exifTIFF(raw)
	if tiff == nil {
		return time.Time{}, false
	}
	return readExifDate(tiff)
}

// jpegOrientation returns the EXIF orientation tag (1-8) of a JPEG, or 0 when
// it is absent or invalid.
func jpegOrientation(raw []byte) int {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 0
	}
	tiff := jpegExifBlock(raw)
	if len(tiff) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	for _, e := range readIFD(tiff, bo, int(bo.Uint32(tiff[4:8]))) {
		if e.tag != 0x0112 || e.typ != 3 || e.count != 1 || e.valOff+2 > len(tiff) {
			continue
		}
		if v := int(bo.Uint16(tiff[e.valOff : e.valOff+2])); v >= 1 && v <= 8 {
			return v
		}
	}
	return 0
}

// exifTIFF returns the TIFF block an EXIF timestamp lives in, unwrapping the
// JPEG APP1 segment when the source is a JPEG.
func exifTIFF(raw []byte) []byte {
	if len(raw) < 4 {
		return nil
	}
	if raw[0] == 0xFF && raw[1] == 0xD8 {
		return jpegExifBlock(raw)
	}
	if isTIFF(raw) {
		return raw
	}
	return nil
}

// jpegExifBlock walks the JPEG segment markers looking for the APP1 segment
// whose payload is an Exif TIFF block. It stops at the start of scan, past
// which there is only compressed pixel data.
func jpegExifBlock(raw []byte) []byte {
	i := 2
	for i+4 <= len(raw) {
		if raw[i] != 0xFF {
			return nil
		}
		marker := raw[i+1]
		switch {
		case marker == 0xFF: // fill byte
			i++
			continue
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8):
			i += 2 // standalone marker, no length
			continue
		case marker == 0xDA: // start of scan: metadata is behind us
			return nil
		}
		segLen := int(binary.BigEndian.Uint16(raw[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(raw) {
			return nil
		}
		seg := raw[i+4 : i+2+segLen]
		if marker == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return seg[6:]
		}
		i += 2 + segLen
	}
	return nil
}

func isTIFF(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	return (b[0] == 'I' && b[1] == 'I' && b[2] == 0x2A && b[3] == 0x00) ||
		(b[0] == 'M' && b[1] == 'M' && b[2] == 0x00 && b[3] == 0x2A)
}

type ifdEntry struct {
	tag    uint16
	typ    uint16
	count  uint32
	val    uint32
	valOff int // offset of the entry's 4-byte value field within the TIFF block
}

// readExifDate parses the TIFF header and the two IFDs that can hold a date.
func readExifDate(tiff []byte) (time.Time, bool) {
	if len(tiff) < 8 {
		return time.Time{}, false
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return time.Time{}, false
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return time.Time{}, false
	}

	var date, original, digitized string
	var hasDate, hasOriginal, hasDigitized bool
	exifIFD := 0

	for _, e := range readIFD(tiff, bo, int(bo.Uint32(tiff[4:8]))) {
		switch e.tag {
		case 0x0132: // DateTime
			if s, ok := readASCII(tiff, e); ok {
				date, hasDate = s, true
			}
		case 0x8769: // ExifIFD pointer
			exifIFD = int(e.val)
		}
	}
	if exifIFD > 0 {
		for _, e := range readIFD(tiff, bo, exifIFD) {
			switch e.tag {
			case 0x9003: // DateTimeOriginal
				if s, ok := readASCII(tiff, e); ok {
					original, hasOriginal = s, true
				}
			case 0x9004: // DateTimeDigitized
				if s, ok := readASCII(tiff, e); ok {
					digitized, hasDigitized = s, true
				}
			}
		}
	}

	for _, c := range []struct {
		value string
		ok    bool
	}{{original, hasOriginal}, {digitized, hasDigitized}, {date, hasDate}} {
		if !c.ok {
			continue
		}
		// EXIF's fixed format is "YYYY:MM:DD HH:MM:SS"; unparseable or
		// placeholder values ("0000:00:00 00:00:00") fall through to the next.
		if t, err := time.ParseInLocation("2006:01:02 15:04:05", c.value, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// readIFD returns the entries of the IFD at off, or nil for an offset this
// block cannot cover.
func readIFD(tiff []byte, bo binary.ByteOrder, off int) []ifdEntry {
	if off < 8 || off+2 > len(tiff) {
		return nil
	}
	n := int(bo.Uint16(tiff[off : off+2]))
	if n <= 0 || off+2+n*12 > len(tiff) {
		return nil
	}
	out := make([]ifdEntry, 0, n)
	for i := 0; i < n; i++ {
		base := off + 2 + i*12
		out = append(out, ifdEntry{
			tag:    bo.Uint16(tiff[base : base+2]),
			typ:    bo.Uint16(tiff[base+2 : base+4]),
			count:  bo.Uint32(tiff[base+4 : base+8]),
			val:    bo.Uint32(tiff[base+8 : base+12]),
			valOff: base + 8,
		})
	}
	return out
}

// readASCII decodes a type-2 (ASCII) entry. Values up to four bytes sit inline
// in the entry; longer ones are stored at an offset.
func readASCII(tiff []byte, e ifdEntry) (string, bool) {
	if e.typ != 2 || e.count == 0 || e.count > 64 {
		return "", false
	}
	start := e.valOff
	if e.count > 4 {
		start = int(e.val)
	}
	end := start + int(e.count)
	if start < 0 || end > len(tiff) {
		return "", false
	}
	b := tiff[start:end]
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	if len(b) == 0 {
		return "", false
	}
	return string(b), true
}
