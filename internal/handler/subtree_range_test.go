package handler

import (
	"testing"

	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/model"
)

// The child and subtree matches moved from `path LIKE 'dir/%'` to a half-open
// byte range, because a leading wildcard cannot be served from the path index —
// SQLite scans the whole table — and it folds ASCII case. These pin that the
// range selects exactly the rows the LIKE did: the direct children, compared
// case-sensitively, with no bleed into a sibling that merely shares characters.

func TestChildPathRangeSelectsExactChildren(t *testing.T) {
	_, db := scopeTestHandler(t)
	user := quotaUser(t, db, 0, 1<<20)

	seed := func(p string, dir bool) {
		f := model.File{
			ID: uuid.New(), UserID: user, Name: p, Path: p, IsDir: dir,
			MimeType: "text/plain", StorageType: "local", StoragePath: p,
		}
		if err := db.Create(&f).Error; err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	seed("data", true)
	seed("data/a.txt", false)
	seed("data/sub", true)
	seed("data/sub/b.txt", false)
	seed("data_backup/c.txt", false) // '_' sorts after the range's upper bound
	seed("dataX/y.txt", false)       // 'X' sorts after the upper bound too
	seed("Data/x.txt", false)        // a case-variant sibling sorts before it

	lower, upper, nested := childPathRange("data")
	if lower == "" || upper == "" || nested == "" {
		t.Fatalf("childPathRange(data) returned empty fragments: %q %q %q", lower, upper, nested)
	}

	var got []model.File
	if err := db.Where("path >= ? AND path < ?", lower, upper).
		Where("path NOT LIKE ? ESCAPE '\\'", nested).
		Order("path").Find(&got).Error; err != nil {
		t.Fatalf("query: %v", err)
	}

	names := make([]string, len(got))
	for i := range got {
		names[i] = got[i].Path
	}
	want := []string{"data/a.txt", "data/sub"}
	if len(names) != len(want) {
		t.Fatalf("direct children = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("direct children = %v, want %v", names, want)
		}
	}
}

func TestChildPathRangeRootHasNoBounds(t *testing.T) {
	// The storage root has no prefix to anchor a range; callers fall back to
	// `path NOT LIKE '%/%'`. The helper must say so with empty fragments.
	if lower, upper, nested := childPathRange(""); lower != "" || upper != "" || nested != "" {
		t.Fatalf("root should have no bounds, got %q %q %q", lower, upper, nested)
	}
}

func TestSubtreeRangeIsCaseSensitive(t *testing.T) {
	h, db := scopeTestHandler(t)
	user := quotaUser(t, db, 0, 1<<20)

	seed := func(p string) {
		f := model.File{
			ID: uuid.New(), UserID: user, Name: p, Path: p,
			MimeType: "text/plain", StorageType: "local", StoragePath: p,
		}
		if err := db.Create(&f).Error; err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	seed("team")
	seed("team/x.txt")
	seed("Team/y.txt") // a case-variant sibling the old LIKE would have caught

	got := h.descendantsOf(user, "team")
	foundChild := false
	for _, d := range got {
		if d.Path == "Team/y.txt" {
			t.Fatalf("subtree range captured a case-variant sibling: %s", d.Path)
		}
		if d.Path == "team/x.txt" {
			foundChild = true
		}
	}
	if !foundChild {
		t.Fatalf("subtree range dropped the real descendant; got %v", got)
	}
}
