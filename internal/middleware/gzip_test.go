package middleware

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func gzipTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(GzipMiddleware())
	r.GET("/api/thing", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"hello": "world"}) })
	r.GET("/api/files/1/download", func(c *gin.Context) { c.String(http.StatusOK, "raw-bytes") })
	r.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	return r
}

func TestGzipCompressesJSON(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/thing", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	gzipTestRouter().ServeHTTP(w, req)

	if got := w.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if cl := w.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("Content-Length = %q, want it dropped for a compressed body", cl)
	}
	gr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	body, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(body) != `{"hello":"world"}` {
		t.Fatalf("body = %q", body)
	}
}

func TestGzipPassthroughWithoutAcceptEncoding(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/thing", nil)
	w := httptest.NewRecorder()
	gzipTestRouter().ServeHTTP(w, req)

	if got := w.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want empty", got)
	}
	if w.Body.String() != `{"hello":"world"}` {
		t.Fatalf("body = %q", w.Body.String())
	}
}

func TestGzipSkipsTransferAndHealthRoutes(t *testing.T) {
	for _, path := range []string{
		"/api/files/1/download",
		"/api/files/1/download-zip",
		"/api/files/1/preview",
		"/api/shares/tok/download",
		"/api/shares/tok/preview",
		"/health",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		gzipTestRouter().ServeHTTP(w, req)
		if got := w.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("%s: Content-Encoding = %q, want empty", path, got)
		}
	}
}

func TestGzipCompressesAPIListsNotTransfers(t *testing.T) {
	if skipGzipPath("/api/files/1/download") == false ||
		skipGzipPath("/api/files/1/preview") == false ||
		skipGzipPath("/api/files/download-zip") == false {
		t.Fatal("raw transfer routes must stay uncompressed")
	}
	if skipGzipPath("/api/files/photos") {
		t.Fatal("/api/files/photos is JSON and should be compressed")
	}
	if skipGzipPath("/api/files/search") {
		t.Fatal("/api/files/search is JSON and should be compressed")
	}
	if skipGzipPath("/api/shares/tok/children") {
		t.Fatal("share children listing is JSON and should be compressed")
	}
}

func TestAcceptGzipParsing(t *testing.T) {
	yes := []string{"gzip", "gzip, deflate", "deflate, gzip;q=1.0", "br;q=1.0, gzip;q=0.5"}
	for _, h := range yes {
		if !acceptsGzip(h) {
			t.Errorf("acceptsGzip(%q) = false, want true", h)
		}
	}
	no := []string{"", "deflate", "br", "zstd, br"}
	for _, h := range no {
		if acceptsGzip(h) {
			t.Errorf("acceptsGzip(%q) = true, want false", h)
		}
	}
}
