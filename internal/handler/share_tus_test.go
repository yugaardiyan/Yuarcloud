package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yuarcloud/yuarcloud/internal/config"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/share"
	"github.com/yuarcloud/yuarcloud/internal/storage"
)

// shareTusHarness mirrors the public share tus routes in cmd/server/main.go,
// with a write link ("write") and a read-only one ("read") on the same folder.
func shareTusHarness(t *testing.T) (*gin.Engine, *gorm.DB, storage.StorageBackend, model.User, model.File, model.File) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(freshDSN(t)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.File{}, &model.ShareLink{}, &model.ShareLinkItem{},
		&model.UploadSession{}, &model.TusUpload{}, &model.AuditLog{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	root := t.TempDir()
	store, err := storage.NewLocalStorage(&config.Config{
		Storage: config.StorageConfig{
			Type:  "local",
			Local: config.LocalConfig{Root: root},
			Chunked: config.ChunkedConfig{
				TempDir: filepath.Join(root, ".yuarcloud-chunks"),
			},
		},
	})
	if err != nil {
		t.Fatalf("storage: %v", err)
	}

	owner := model.User{
		ID: uuid.New(), Username: "owner", Email: "owner@t.local",
		PasswordHash: "x", Role: "user", IsActive: true,
	}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}

	shared := model.File{
		ID: uuid.New(), UserID: owner.ID, Name: "Shared", Path: "Shared",
		IsDir: true, MimeType: "inode/directory", StorageType: "local", StoragePath: "Shared",
	}
	other := model.File{
		ID: uuid.New(), UserID: owner.ID, Name: "Other", Path: "Other",
		IsDir: true, MimeType: "inode/directory", StorageType: "local", StoragePath: "Other",
	}
	for _, dir := range []*model.File{&shared, &other} {
		if err := db.Create(dir).Error; err != nil {
			t.Fatalf("seed dir %s: %v", dir.Name, err)
		}
	}

	for _, link := range []model.ShareLink{
		{ID: uuid.New(), UserID: owner.ID, FileID: shared.ID, Token: "write", IsActive: true, Permission: "write"},
		{ID: uuid.New(), UserID: owner.ID, FileID: shared.ID, Token: "read", IsActive: true, Permission: "read"},
	} {
		if err := db.Create(&link).Error; err != nil {
			t.Fatalf("seed link %s: %v", link.Token, err)
		}
	}

	svc := share.NewShareService(db, "", 0, 0, false, 0)
	h := NewShareHandler(db, svc, store)
	h.SetFileHandler(NewFileHandler(db, store, nil))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/shares/:token/tus", h.CreateShareTus)
	router.HEAD("/api/shares/:token/tus/:uploadId", h.HeadShareTus)
	router.PATCH("/api/shares/:token/tus/:uploadId", h.PatchShareTus)
	router.GET("/api/shares/:token/tus/:uploadId/status", h.StatusShareTus)
	router.DELETE("/api/shares/:id/tus/:uploadId", h.DeleteShareTus)

	return router, db, store, owner, shared, other
}

func shareTusMetadata(name, parentID string) string {
	md := "filename " + base64.StdEncoding.EncodeToString([]byte(name))
	if parentID != "" {
		md += ",parent_id " + base64.StdEncoding.EncodeToString([]byte(parentID))
	}
	return md
}

func shareTusCreate(t *testing.T, router *gin.Engine, token, name, parentID string, size int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/shares/"+token+"/tus", nil)
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Length", strconv.Itoa(size))
	req.Header.Set("Upload-Metadata", shareTusMetadata(name, parentID))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func shareTusPatch(t *testing.T, router *gin.Engine, token, id string, offset int, payload []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/api/shares/"+token+"/tus/"+id, bytes.NewReader(payload))
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Offset", strconv.Itoa(offset))
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// A visitor's resumable upload must land in the shared folder, owned by the
// link's creator, and — the point of tus — survive being sent as two PATCHes.
func TestShareTusUploadWritesIntoSharedFolder(t *testing.T) {
	router, db, store, owner, shared, _ := shareTusHarness(t)

	content := []byte("the quick brown fox jumps over the lazy dog")
	created := shareTusCreate(t, router, "write", "report.txt", shared.ID.String(), len(content))
	if created.Code != http.StatusCreated {
		t.Fatalf("create: status %d, body %s", created.Code, created.Body.String())
	}
	location := created.Header().Get("Location")
	const wantPrefix = "/api/shares/write/tus/"
	if len(location) <= len(wantPrefix) || location[:len(wantPrefix)] != wantPrefix {
		t.Fatalf("Location = %q, want prefix %q", location, wantPrefix)
	}
	id := filepath.Base(location)

	half := len(content) / 2
	if w := shareTusPatch(t, router, "write", id, 0, content[:half]); w.Code != http.StatusNoContent {
		t.Fatalf("patch 1: status %d, body %s", w.Code, w.Body.String())
	}
	if w := shareTusPatch(t, router, "write", id, half, content[half:]); w.Code != http.StatusNoContent {
		t.Fatalf("patch 2: status %d, body %s", w.Code, w.Body.String())
	}

	status := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/shares/write/tus/"+id+"/status", nil)
	router.ServeHTTP(status, req)
	if status.Code != http.StatusOK {
		t.Fatalf("status: %d, body %s", status.Code, status.Body.String())
	}

	var file model.File
	if err := db.First(&file, "path = ?", "Shared/report.txt").Error; err != nil {
		t.Fatalf("file row missing: %v", err)
	}
	if file.UserID != owner.ID {
		t.Fatalf("upload charged to %s, want owner %s", file.UserID, owner.ID)
	}
	if file.ParentID == nil || *file.ParentID != shared.ID {
		t.Fatalf("parent id = %v, want %s", file.ParentID, shared.ID)
	}

	reader, err := store.Read(context.Background(), "Shared/report.txt")
	if err != nil {
		t.Fatalf("read stored file: %v", err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read bytes: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("stored bytes = %q, want %q", got, content)
	}
}

// The engine finds a session by its owner and id; a visitor is neither. Only
// the share scope may stand between the link and the owner's other uploads.
func TestShareTusSessionOutsideScopeIsHidden(t *testing.T) {
	router, db, _, owner, _, _ := shareTusHarness(t)

	foreign := model.TusUpload{
		ID: uuid.New(), UserID: owner.ID, Filename: "secret.bin",
		TargetPath: "Other/secret.bin", TotalSize: 100, Status: "uploading",
	}
	if err := db.Create(&foreign).Error; err != nil {
		t.Fatalf("seed session: %v", err)
	}

	req := httptest.NewRequest(http.MethodHead, "/api/shares/write/tus/"+foreign.ID.String(), nil)
	req.Header.Set("Tus-Resumable", "1.0.0")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404; body %s", w.Code, w.Body.String())
	}
}

func TestShareTusRefusesReadOnlyLink(t *testing.T) {
	router, _, _, _, _, _ := shareTusHarness(t)

	created := shareTusCreate(t, router, "read", "nope.bin", "", 10)
	if created.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", created.Code, created.Body.String())
	}
}
