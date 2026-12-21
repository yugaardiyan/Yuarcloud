package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yuarcloud/yuarcloud/internal/admin"
	"github.com/yuarcloud/yuarcloud/internal/model"
)

func TestAdminPaginationClampsPageAndSize(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(freshDSN(t)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	svc := admin.NewAdminService(db)
	h := NewAdminHandler(db, svc, nil, nil, nil)

	cases := []struct {
		name     string
		path     string
		endpoint func(*gin.Context)
		wantPage int
		wantSize int
	}{
		{"users negative page", "/api/admin/users?page=-4&page_size=9999", h.GetUsers, 1, 200},
		{"users empty page size", "/api/admin/users?page=0&page_size=0", h.GetUsers, 1, 20},
		{"audit negative page", "/api/admin/audit-logs?page=-2&page_size=5000", h.GetAuditLogs, 1, 200},
		{"audit negative page size", "/api/admin/audit-logs?page=0&page_size=-5", h.GetAuditLogs, 1, 50},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, tc.path, nil)
			tc.endpoint(c)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			var body struct {
				Page     int `json:"page"`
				PageSize int `json:"pageSize"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Page != tc.wantPage || body.PageSize != tc.wantSize {
				t.Fatalf("page/pageSize = %d/%d, want %d/%d", body.Page, body.PageSize, tc.wantPage, tc.wantSize)
			}
		})
	}
}
