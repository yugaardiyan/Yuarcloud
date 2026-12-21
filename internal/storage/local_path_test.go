package storage

import (
	"path/filepath"
	"testing"
)

func TestSafePathElementRejectsDotSegments(t *testing.T) {
	for _, raw := range []string{".", "..", "a/..", "/", "\\.."} {
		if got := safePathElement(raw); got != "" {
			t.Errorf("safePathElement(%q) = %q, want empty", raw, got)
		}
	}
	for raw, want := range map[string]string{
		"../x":    "x",
		"a/b.txt": "b.txt",
		"a/.":     "a",
		"name":    "name",
		"":        "",
	} {
		if got := safePathElement(raw); got != want {
			t.Errorf("safePathElement(%q) = %q, want %q", raw, got, want)
		}
	}

	ls := &LocalStorage{tempDir: t.TempDir()}
	got := ls.resolveTempPath("..", "file.txt")
	if filepath.Dir(got) != ls.tempDir {
		t.Errorf("resolveTempPath with .. escaped tempDir: %q", got)
	}
}
