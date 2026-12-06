package database

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yuarcloud/yuarcloud/internal/model"
)

func searchIndexDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(sqliteDSN(filepath.Join(t.TempDir(), "fts.db"))), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.File{}, &model.Setting{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func seedSearchFile(t *testing.T, db *gorm.DB, userID uuid.UUID, name string) model.File {
	t.Helper()
	f := model.File{
		ID: uuid.New(), UserID: userID, Name: name, Path: name,
		StorageType: "local", StoragePath: name,
	}
	if err := db.Create(&f).Error; err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	return f
}

// seedSearchUser creates the owner the file rows hang off; files.user_id is a
// foreign key, so a random UUID is rejected before the search index is even
// involved.
func seedSearchUser(t *testing.T, db *gorm.DB) uuid.UUID {
	t.Helper()
	u := model.User{
		ID: uuid.New(), Username: "fts-" + uuid.NewString()[:8],
		Email: uuid.NewString()[:8] + "@t.local", PasswordHash: "x", Role: "user", IsActive: true,
	}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return u.ID
}

// searchNames runs the same subquery the handler builds and returns the matching
// names in the same order the handler asks for.
func searchNames(t *testing.T, db *gorm.DB, pattern string) []string {
	t.Helper()
	var files []model.File
	if err := db.Where("rowid IN (?)", SearchSubquery(db, pattern)).Order("name").Find(&files).Error; err != nil {
		t.Fatalf("search %q: %v", pattern, err)
	}
	out := make([]string, len(files))
	for i := range files {
		out[i] = files[i].Name
	}
	return out
}

func assertNames(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The whole point of the trigram index is that a substring search returns
// exactly what LIKE returned before — including the parts of LIKE's behaviour
// that are easy to get wrong, like ASCII case folding and the absence of
// diacritic folding.
func TestSearchIndexMatchesLikeSemantics(t *testing.T) {
	db := searchIndexDB(t)
	if !SetupSearchIndex(db) {
		t.Skip("FTS5 not compiled in; build with -tags sqlite_fts5")
	}
	if !SearchIndexEnabled(db) {
		t.Fatal("SearchIndexEnabled is false after a successful SetupSearchIndex")
	}

	uid := seedSearchUser(t, db)
	seedSearchFile(t, db, uid, "Quarterly Report Final.pdf")
	seedSearchFile(t, db, uid, "Holiday_Photo.JPG")
	seedSearchFile(t, db, uid, "café menu.txt")
	seedSearchFile(t, db, uid, "REPORT-draft.docx")

	// Case folds exactly as LIKE does for ASCII.
	assertNames(t, searchNames(t, db, "%report%"), []string{"Quarterly Report Final.pdf", "REPORT-draft.docx"})
	assertNames(t, searchNames(t, db, "%port%"), []string{"Quarterly Report Final.pdf", "REPORT-draft.docx"})
	assertNames(t, searchNames(t, db, "%photo%"), []string{"Holiday_Photo.JPG"})

	// Diacritics are not folded, matching the current LIKE behaviour.
	assertNames(t, searchNames(t, db, "%café%"), []string{"café menu.txt"})
	assertNames(t, searchNames(t, db, "%cafe%"), nil)
}

// Triggers are what let the index ride along with every write path — create,
// copy, rename, adopt — without those call sites knowing about it. If they
// drift, a freshly renamed file becomes unfindable while its old name keeps
// matching.
func TestSearchIndexTracksWrites(t *testing.T) {
	db := searchIndexDB(t)
	if !SetupSearchIndex(db) {
		t.Skip("FTS5 not compiled in; build with -tags sqlite_fts5")
	}

	uid := seedSearchUser(t, db)
	f := seedSearchFile(t, db, uid, "Holiday_Photo.JPG")
	assertNames(t, searchNames(t, db, "%holiday%"), []string{"Holiday_Photo.JPG"})

	// Rename: the AFTER UPDATE OF name trigger swaps the indexed name.
	if err := db.Model(&model.File{}).Where("id = ?", f.ID).Update("name", "Vacation_Photo.JPG").Error; err != nil {
		t.Fatalf("rename: %v", err)
	}
	assertNames(t, searchNames(t, db, "%holiday%"), nil)
	assertNames(t, searchNames(t, db, "%vacation%"), []string{"Vacation_Photo.JPG"})

	// A path-only rewrite must not disturb the index.
	if err := db.Model(&model.File{}).Where("id = ?", f.ID).Update("path", "moved/Vacation_Photo.JPG").Error; err != nil {
		t.Fatalf("move: %v", err)
	}
	assertNames(t, searchNames(t, db, "%vacation%"), []string{"Vacation_Photo.JPG"})

	// Hard delete removes it.
	if err := db.Unscoped().Delete(&model.File{}, "id = ?", f.ID).Error; err != nil {
		t.Fatalf("delete: %v", err)
	}
	assertNames(t, searchNames(t, db, "%vacation%"), nil)
}

// Rows that predate the index are picked up by the one-time backfill, and a
// second boot reuses the index rather than rebuilding it.
func TestSearchIndexBackfillsExistingRows(t *testing.T) {
	db := searchIndexDB(t)

	// Seed before the index exists, the way an upgrade finds an existing library.
	uid := seedSearchUser(t, db)
	seedSearchFile(t, db, uid, "Quarterly Report Final.pdf")

	if !SetupSearchIndex(db) {
		t.Skip("FTS5 not compiled in; build with -tags sqlite_fts5")
	}
	assertNames(t, searchNames(t, db, "%report%"), []string{"Quarterly Report Final.pdf"})

	var done int64
	if err := db.Raw("SELECT count(*) FROM settings WHERE key = ?", searchMarkerKey).Scan(&done).Error; err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if done != 1 {
		t.Fatalf("backfill marker not written, got %d rows", done)
	}

	// A second setup is a no-op and still leaves search working.
	if !SetupSearchIndex(db) {
		t.Fatal("second SetupSearchIndex returned false")
	}
	assertNames(t, searchNames(t, db, "%report%"), []string{"Quarterly Report Final.pdf"})
}
