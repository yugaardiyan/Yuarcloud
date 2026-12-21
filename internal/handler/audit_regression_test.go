package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yuarcloud/yuarcloud/internal/middleware"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/scope"
	"github.com/yuarcloud/yuarcloud/internal/share"
)

func folderNodeHasPath(nodes []model.FolderNode, want string) bool {
	for i := range nodes {
		if nodes[i].Path == want || folderNodeHasPath(nodes[i].Children, want) {
			return true
		}
	}
	return false
}

func TestFolderTreeIncludesGrandchildrenForScopedUser(t *testing.T) {
	h, db, _ := collisionHarness(t)
	user := quotaUser(t, db, 0, 0)

	rows := []model.File{
		{ID: uuid.New(), UserID: user, Name: "home", Path: "home", IsDir: true, StoragePath: "home"},
		{ID: uuid.New(), UserID: user, Name: "album", Path: "home/album", IsDir: true, StoragePath: "home/album"},
		{ID: uuid.New(), UserID: user, Name: "day1", Path: "home/album/day1", IsDir: true, StoragePath: "home/album/day1"},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed folder %d: %v", i, err)
		}
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/files/folders/tree", nil)
	c.Set(middleware.UserIDContextKey, user)
	c.Set(middleware.ScopeContextKey, scope.New("home"))
	h.FolderTree(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Folders []model.FolderNode `json:"folders"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !folderNodeHasPath(body.Folders, "album") {
		t.Fatalf("album missing from tree: %s", w.Body.String())
	}
	if !folderNodeHasPath(body.Folders, "album/day1") {
		t.Fatalf("grandchild missing from scoped tree: %s", w.Body.String())
	}
}

func TestMemoriesFindsOlderYearsBeyondRecentScan(t *testing.T) {
	h, db, _, _, userID := adoptionTestHarness(t)

	now := time.Now()
	recent := now.AddDate(0, 0, -2)
	old := time.Date(now.Year()-3, now.Month(), now.Day(), 12, 0, 0, 0, time.Local)

	rows := make([]model.File, 0, 2006)
	for i := 0; i < memoriesScan+5; i++ {
		rows = append(rows, model.File{
			ID: uuid.New(), UserID: userID,
			Name: fmt.Sprintf("recent-%d.jpg", i), Path: fmt.Sprintf("recent-%d.jpg", i),
			MimeType: "image/jpeg", TakenAt: &recent,
		})
	}
	oldRow := model.File{
		ID: uuid.New(), UserID: userID, Name: "old.jpg", Path: "old.jpg",
		MimeType: "image/jpeg", TakenAt: &old,
	}
	rows = append(rows, oldRow)
	if err := db.CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("seed media: %v", err)
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/files/photos/memories", nil)
	c.Set(middleware.ScopeContextKey, scope.New(""))
	h.Memories(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Groups []struct {
			Year  int                  `json:"year"`
			Files []model.FileResponse `json:"files"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Groups) != 1 || body.Groups[0].Year != old.Year() {
		t.Fatalf("groups = %+v, want one group for %d", body.Groups, old.Year())
	}
	if len(body.Groups[0].Files) != 1 || body.Groups[0].Files[0].Name != "old.jpg" {
		t.Fatalf("files = %+v, want old.jpg", body.Groups[0].Files)
	}
}

func trashRow(t *testing.T, h *FileHandler, root string, user uuid.UUID, row model.File) model.File {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(row.Path))
	if row.IsDir {
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir parent %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte("bytes"), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	row.UserID = user
	row.IsTrashed = true
	row.StorageType = "local"
	row.StoragePath = row.Path
	if err := h.db.Create(&row).Error; err != nil {
		t.Fatalf("seed trash row %s: %v", row.Path, err)
	}
	return row
}

func TestRestoreAndDeleteTrashedDescendantUsePhysicalRoot(t *testing.T) {
	h, _, root := collisionHarness(t)
	user := quotaUser(t, h.db, 0, 0)

	rootID := uuid.New()
	childID := uuid.New()
	prefix := trashPrefixFor(rootID)
	trashRow(t, h, root, user, model.File{
		ID: rootID, Name: "folder", Path: prefix, OriginalPath: "folder",
		IsDir: true, IsTrashed: true,
	})
	child := trashRow(t, h, root, user, model.File{
		ID: childID, Name: "a.txt", Path: prefix + "/a.txt", OriginalPath: "folder/a.txt",
		IsTrashed: true,
	})

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/files/"+child.ID.String()+"/restore", nil)
	c.Params = gin.Params{{Key: "id", Value: child.ID.String()}}
	c.Set(middleware.UserIDContextKey, user)
	c.Set(middleware.ScopeContextKey, scope.New(""))
	h.RestoreFromTrash(c)
	if w.Code != http.StatusOK {
		t.Fatalf("restore child -> %d %s", w.Code, w.Body.String())
	}

	var restoredRoot, restoredChild model.File
	if err := h.db.First(&restoredRoot, "id = ?", rootID).Error; err != nil {
		t.Fatalf("reload root: %v", err)
	}
	if restoredRoot.Path != "folder" || restoredRoot.IsTrashed {
		t.Errorf("root after restore = path %q trashed %v, want folder/false", restoredRoot.Path, restoredRoot.IsTrashed)
	}
	if err := h.db.First(&restoredChild, "id = ?", childID).Error; err != nil {
		t.Fatalf("reload child: %v", err)
	}
	if restoredChild.Path != "folder/a.txt" || restoredChild.IsTrashed {
		t.Errorf("child after restore = path %q trashed %v, want folder/a.txt/false", restoredChild.Path, restoredChild.IsTrashed)
	}
	if _, err := os.Stat(filepath.Join(root, "folder", "a.txt")); err != nil {
		t.Errorf("restored bytes missing: %v", err)
	}

	root2ID := uuid.New()
	child2ID := uuid.New()
	prefix2 := trashPrefixFor(root2ID)
	trashRow(t, h, root, user, model.File{
		ID: root2ID, Name: "folder2", Path: prefix2, OriginalPath: "folder2",
		IsDir: true, IsTrashed: true,
	})
	child2 := trashRow(t, h, root, user, model.File{
		ID: child2ID, Name: "b.txt", Path: prefix2 + "/b.txt", OriginalPath: "folder2/b.txt",
		IsTrashed: true,
	})

	dw := httptest.NewRecorder()
	dc, _ := gin.CreateTestContext(dw)
	dc.Request = httptest.NewRequest(http.MethodDelete, "/api/files/"+child2.ID.String()+"/permanent", nil)
	dc.Params = gin.Params{{Key: "id", Value: child2.ID.String()}}
	dc.Set(middleware.UserIDContextKey, user)
	dc.Set(middleware.ScopeContextKey, scope.New(""))
	h.DeletePermanently(dc)
	if dw.Code != http.StatusOK {
		t.Fatalf("delete child permanently -> %d %s", dw.Code, dw.Body.String())
	}
	var remaining int64
	h.db.Model(&model.File{}).Where("id IN ?", []uuid.UUID{root2ID, child2ID}).Count(&remaining)
	if remaining != 0 {
		t.Errorf("%d rows remain after deleting child permanently, want 0", remaining)
	}
	if _, err := os.Stat(filepath.Join(root, prefix2)); !os.IsNotExist(err) {
		t.Errorf("trash folder still on disk after permanent delete: %v", err)
	}
}

func uploadToParentRequest(t *testing.T, filename, parentID string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if parentID != "" {
		if err := mw.WriteField("parent_id", parentID); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/files/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestUploadRejectsMissingOrTrashedParent(t *testing.T) {
	h, db, root := collisionHarness(t)
	user := quotaUser(t, db, 0, 1000)

	run := func(parentID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = uploadToParentRequest(t, "orphan.txt", parentID, []byte("hello"))
		c.Set(middleware.UserIDContextKey, user)
		c.Set(middleware.ScopeContextKey, scope.New(""))
		h.UploadFile(c)
		return w
	}

	if w := run(uuid.New().String()); w.Code != http.StatusBadRequest {
		t.Fatalf("missing parent -> %d %s, want 400", w.Code, w.Body.String())
	}

	trashedID := uuid.New()
	trashPath := trashPrefixFor(trashedID)
	if err := db.Create(&model.File{
		ID: trashedID, UserID: user, Name: "gone", Path: trashPath,
		IsDir: true, IsTrashed: true, StorageType: "local", StoragePath: trashPath,
	}).Error; err != nil {
		t.Fatalf("seed trashed folder: %v", err)
	}
	if w := run(trashedID.String()); w.Code != http.StatusBadRequest {
		t.Fatalf("trashed parent -> %d %s, want 400", w.Code, w.Body.String())
	}

	var rows int64
	db.Model(&model.File{}).Where("name = ?", "orphan.txt").Count(&rows)
	if rows != 0 {
		t.Fatalf("upload created %d rows despite an invalid parent", rows)
	}
	if _, err := os.Stat(filepath.Join(root, "orphan.txt")); !os.IsNotExist(err) {
		t.Fatalf("upload wrote orphan.txt at the root despite an invalid parent")
	}

	// A live parent still works and places the file inside it.
	parentID := uuid.New()
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.File{
		ID: parentID, UserID: user, Name: "inbox", Path: "inbox",
		IsDir: true, StorageType: "local", StoragePath: "inbox",
	}).Error; err != nil {
		t.Fatalf("seed live folder: %v", err)
	}
	if w := run(parentID.String()); w.Code != http.StatusCreated {
		t.Fatalf("live parent -> %d %s, want 201", w.Code, w.Body.String())
	}
	var row model.File
	if err := db.First(&row, "path = ?", "inbox/orphan.txt").Error; err != nil {
		t.Fatalf("upload into live parent was not placed inside it: %v", err)
	}
}

func TestCopyAutoRenamesAroundUnrowedDiskFile(t *testing.T) {
	h, db, root := collisionHarness(t)
	user := quotaUser(t, db, 0, 1000)

	for _, dir := range []string{"inbox", "dest"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "inbox", "x.txt"), []byte("SOURCE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dest", "x.txt"), []byte("OCCUPIED"), 0o644); err != nil {
		t.Fatal(err)
	}

	inbox := model.File{ID: uuid.New(), UserID: user, Name: "inbox", Path: "inbox", IsDir: true, StorageType: "local", StoragePath: "inbox"}
	dest := model.File{ID: uuid.New(), UserID: user, Name: "dest", Path: "dest", IsDir: true, StorageType: "local", StoragePath: "dest"}
	src := model.File{ID: uuid.New(), UserID: user, Name: "x.txt", Path: "inbox/x.txt", Size: 6, MimeType: "text/plain", StorageType: "local", StoragePath: "inbox/x.txt"}
	for _, row := range []*model.File{&inbox, &dest, &src} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %s: %v", row.Path, err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/files/"+src.ID.String()+"/copy",
		strings.NewReader(`{"target_parent_id":"`+dest.ID.String()+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Params = gin.Params{{Key: "id", Value: src.ID.String()}}
	c.Set(middleware.UserIDContextKey, user)
	c.Set(middleware.RoleContextKey, "user")
	c.Set(middleware.ScopeContextKey, scope.New(""))
	h.CopyFile(c)

	if w.Code != http.StatusCreated {
		t.Fatalf("copy -> %d %s, want 201", w.Code, w.Body.String())
	}
	var created model.File
	if err := db.Where("path = ?", "dest/x (2).txt").First(&created).Error; err != nil {
		t.Fatalf("copy did not auto-rename around the unrowed disk file: %v", err)
	}
	occupied, err := os.ReadFile(filepath.Join(root, "dest", "x.txt"))
	if err != nil || string(occupied) != "OCCUPIED" {
		t.Fatalf("existing unrowed file changed: %q, %v", occupied, err)
	}
	copied, err := os.ReadFile(filepath.Join(root, "dest", "x (2).txt"))
	if err != nil || string(copied) != "SOURCE" {
		t.Fatalf("copied bytes = %q, %v", copied, err)
	}
}

func TestCopySubtreeLinksClonedParents(t *testing.T) {
	h, db, root := collisionHarness(t)
	user := quotaUser(t, db, 0, 1<<20)

	if err := os.MkdirAll(filepath.Join(root, "album", "day1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "album", "a.txt"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "album", "day1", "b.txt"), []byte("B"), 0o644); err != nil {
		t.Fatal(err)
	}

	album := model.File{ID: uuid.New(), UserID: user, Name: "album", Path: "album", IsDir: true, StorageType: "local", StoragePath: "album"}
	day := model.File{ID: uuid.New(), UserID: user, ParentID: &album.ID, Name: "day1", Path: "album/day1", IsDir: true, StorageType: "local", StoragePath: "album/day1"}
	a := model.File{ID: uuid.New(), UserID: user, ParentID: &album.ID, Name: "a.txt", Path: "album/a.txt", Size: 1, StorageType: "local", StoragePath: "album/a.txt"}
	b := model.File{ID: uuid.New(), UserID: user, ParentID: &day.ID, Name: "b.txt", Path: "album/day1/b.txt", Size: 1, StorageType: "local", StoragePath: "album/day1/b.txt"}
	for _, row := range []*model.File{&album, &day, &a, &b} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %s: %v", row.Path, err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/files/"+album.ID.String()+"/copy", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Params = gin.Params{{Key: "id", Value: album.ID.String()}}
	c.Set(middleware.UserIDContextKey, user)
	c.Set(middleware.RoleContextKey, "user")
	c.Set(middleware.ScopeContextKey, scope.New(""))
	h.CopyFile(c)
	if w.Code != http.StatusCreated {
		t.Fatalf("copy -> %d %s, want 201", w.Code, w.Body.String())
	}

	var copies []model.File
	if err := db.Where("path = ? OR path LIKE ?", "album (2)", "album (2)/%").Find(&copies).Error; err != nil {
		t.Fatalf("query copies: %v", err)
	}
	byPath := make(map[string]model.File, len(copies))
	for _, row := range copies {
		byPath[row.Path] = row
	}
	rootCopy := byPath["album (2)"]
	dayCopy := byPath["album (2)/day1"]
	aCopy := byPath["album (2)/a.txt"]
	bCopy := byPath["album (2)/day1/b.txt"]
	if rootCopy.ID == uuid.Nil || dayCopy.ID == uuid.Nil || aCopy.ID == uuid.Nil || bCopy.ID == uuid.Nil {
		t.Fatalf("missing copied rows: %+v", byPath)
	}
	if dayCopy.ParentID == nil || *dayCopy.ParentID != rootCopy.ID {
		t.Fatalf("copied subfolder parent = %v, want %s", dayCopy.ParentID, rootCopy.ID)
	}
	if aCopy.ParentID == nil || *aCopy.ParentID != rootCopy.ID {
		t.Fatalf("copied root file parent = %v, want %s", aCopy.ParentID, rootCopy.ID)
	}
	if bCopy.ParentID == nil || *bCopy.ParentID != dayCopy.ID {
		t.Fatalf("copied nested file parent = %v, want %s", bCopy.ParentID, dayCopy.ID)
	}
}

func TestDeleteShareHandlersReturnNotFound(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(freshDSN(t)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.File{}, &model.ShareLink{}, &model.ShareLinkItem{}, &model.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner := model.User{ID: uuid.New(), Username: "owner", Email: "owner@test", PasswordHash: "x", IsActive: true}
	stranger := model.User{ID: uuid.New(), Username: "stranger", Email: "stranger@test", PasswordHash: "x", IsActive: true}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&stranger).Error; err != nil {
		t.Fatal(err)
	}
	file := model.File{ID: uuid.New(), UserID: owner.ID, Name: "doc.txt", Path: "doc.txt", Size: 1, MimeType: "text/plain"}
	if err := db.Create(&file).Error; err != nil {
		t.Fatal(err)
	}
	link := model.ShareLink{ID: uuid.New(), UserID: owner.ID, FileID: file.ID, Token: "delete", IsActive: true, Permission: "read"}
	if err := db.Create(&link).Error; err != nil {
		t.Fatal(err)
	}

	svc := share.NewShareService(db, "", 0, 0, false, 0)
	userHandler := NewShareHandler(db, svc, nil)
	adminHandler := NewAdminHandler(db, nil, nil, svc, nil)

	callUser := func(userID uuid.UUID, id string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/shares/"+id, nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		c.Params = gin.Params{{Key: "id", Value: id}}
		c.Set(middleware.UserIDContextKey, userID)
		c.Set(middleware.RoleContextKey, "user")
		userHandler.DeleteShare(c)
		return w.Code
	}
	callAdmin := func(id string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/admin/shares/"+id, nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		c.Params = gin.Params{{Key: "id", Value: id}}
		adminHandler.DeleteShare(c)
		return w.Code
	}

	if code := callUser(stranger.ID, link.ID.String()); code != http.StatusNotFound {
		t.Fatalf("non-owner delete status = %d, want 404", code)
	}
	var count int64
	db.Model(&model.ShareLink{}).Where("id = ?", link.ID).Count(&count)
	if count != 1 {
		t.Fatalf("non-owner delete removed the link")
	}
	if code := callUser(owner.ID, link.ID.String()); code != http.StatusOK {
		t.Fatalf("owner delete status = %d, want 200", code)
	}
	if code := callUser(owner.ID, link.ID.String()); code != http.StatusNotFound {
		t.Fatalf("second owner delete status = %d, want 404", code)
	}
	if code := callAdmin(uuid.New().String()); code != http.StatusNotFound {
		t.Fatalf("admin delete missing status = %d, want 404", code)
	}
}
