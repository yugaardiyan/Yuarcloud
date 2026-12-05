package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/middleware"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/scope"
)

// Trashing a folder with its contents puts the whole subtree in one
// id-namespaced trash folder, so the listing must show the folder once and not
// every row inside it — while still showing a file that was trashed on its own
// in its own folder.
func TestListTrashShowsTopLevelOnly(t *testing.T) {
	h, db, _ := collisionHarness(t)
	user := quotaUser(t, db, 0, 0)

	parent := uuid.New()
	child := uuid.New()
	solo := uuid.New()

	parentPath := trashPrefixFor(parent)
	rows := []model.File{
		{ID: parent, UserID: user, Name: "docs", Path: parentPath, IsTrashed: true, IsDir: true,
			StorageType: "local", StoragePath: parentPath},
		{ID: child, UserID: user, Name: "a.txt", Path: parentPath + "/a.txt", IsTrashed: true,
			StorageType: "local", StoragePath: parentPath + "/a.txt"},
		{ID: solo, UserID: user, Name: "note.txt", Path: trashPrefixFor(solo), IsTrashed: true,
			StorageType: "local", StoragePath: trashPrefixFor(solo)},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/trash", nil)
	c.Set(middleware.UserIDContextKey, user)
	c.Set(middleware.ScopeContextKey, scope.New(""))
	h.ListTrash(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	names := map[string]bool{}
	for _, f := range body.Files {
		if name, ok := f["name"].(string); ok {
			names[name] = true
		}
	}
	if !names["docs"] {
		t.Errorf("the trashed folder itself is missing: %v", names)
	}
	if !names["note.txt"] {
		t.Errorf("a file trashed on its own is missing: %v", names)
	}
	if names["a.txt"] {
		t.Errorf("a child of a trashed folder leaked into the top level: %v", names)
	}
}
