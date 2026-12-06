package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/database"
	"github.com/yuarcloud/yuarcloud/internal/middleware"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/scope"
)

// The handler picks FTS only when the database actually has the index. This
// exercises the real Search endpoint against one, so a regression in the wiring
// (setter not called, wrong subquery, scope dropped) fails a test rather than
// silently falling back to a scan.
func TestSearchUsesTrigramIndex(t *testing.T) {
	db := authTestDB(t)
	if err := db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatalf("migrate settings: %v", err)
	}
	if !database.SetupSearchIndex(db) {
		t.Skip("FTS5 not compiled in; build with -tags sqlite_fts5")
	}

	h := NewFileHandler(db, nil, nil)
	h.SetSearchIndex(true)

	user := seedAccount(t, db, "searcher", "user", true)
	seed := func(name string) {
		f := model.File{ID: uuid.New(), UserID: user.ID, Name: name, Path: name, StorageType: "local", StoragePath: name}
		if err := db.Create(&f).Error; err != nil {
			t.Fatalf("seed %q: %v", name, err)
		}
	}
	seed("Quarterly Report Final.pdf")
	seed("Holiday_Photo.JPG")
	seed("café menu.txt")

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/files/search?q=report", nil)
	c.Set(middleware.UserIDContextKey, user.ID)
	c.Set(middleware.ScopeContextKey, scope.New(""))

	h.Search(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Files []model.FileResponse `json:"files"`
		Count int                  `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	if body.Count != 1 || len(body.Files) != 1 || body.Files[0].Name != "Quarterly Report Final.pdf" {
		t.Fatalf("search report = %+v", body)
	}
}
