package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// GzipMiddleware compresses text responses for clients that ask for it.
//
// Only responses that benefit are touched. Bytes that are already compressed
// (images, video, audio, archives) and the routes that stream file contents —
// which answer Range and set their own Content-Length — are left alone, where
// re-encoding would spend CPU to make the payload larger and break resumable
// downloads. JSON API responses and the SPA shell, the two things every session
// fetches repeatedly, are where the win is.
//
// A writer pool keeps one allocation per request off the hot path. This is a
// deliberately small local implementation rather than a dependency: the skip
// rules are specific to this server's routes.
func GzipMiddleware() gin.HandlerFunc {
	pool := &sync.Pool{New: func() interface{} {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	}}

	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions ||
			c.GetHeader("Range") != "" ||
			!acceptsGzip(c.GetHeader("Accept-Encoding")) ||
			skipGzipPath(c.Request.URL.Path) {
			c.Next()
			return
		}

		orig := c.Writer
		gz := pool.Get().(*gzip.Writer)
		gz.Reset(orig)

		c.Writer = &gzipResponseWriter{ResponseWriter: orig, gz: gz}
		c.Header("Content-Encoding", "gzip")
		// Caches (and any intermediate proxy) must key on the encoding.
		c.Header("Vary", "Accept-Encoding")

		defer func() {
			gz.Close() //nolint:errcheck // the client may have gone away
			gz.Reset(io.Discard)
			pool.Put(gz)
		}()

		c.Next()
	}
}

type gzipResponseWriter struct {
	gin.ResponseWriter
	gz *gzip.Writer
}

// WriteHeader drops the headers that a compressed body invalidates: the length
// is not known until the writer closes, and a bodiless status must not claim to
// be gzipped.
func (w *gzipResponseWriter) WriteHeader(code int) {
	if code == http.StatusNoContent || code == http.StatusNotModified {
		w.Header().Del("Content-Encoding")
	}
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) WriteString(s string) (int, error) {
	w.Header().Del("Content-Length")
	return w.gz.Write([]byte(s))
}

func (w *gzipResponseWriter) Write(b []byte) (int, error) {
	w.Header().Del("Content-Length")
	return w.gz.Write(b)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		enc := strings.TrimSpace(part)
		if i := strings.IndexByte(enc, ';'); i >= 0 {
			enc = strings.TrimSpace(enc[:i])
		}
		if strings.EqualFold(enc, "gzip") {
			return true
		}
	}
	return false
}

// skipGzipPath reports the routes that carry file bytes or otherwise set their
// own Content-Length. Their payloads are already compressed, are served with
// Range, or are small enough not to matter.
func skipGzipPath(p string) bool {
	switch {
	case p == "/health":
		return true
	case strings.HasPrefix(p, "/assets/"):
		return true
	case strings.HasSuffix(p, "/tus"), strings.Contains(p, "/tus/"):
		return true
	case isRawAPIRoute(p):
		return true
	}

	// The SPA fallback serves real files (favicon, og image, robots) when they
	// exist. Compressing a bitmap or an archive is wasted work.
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".tiff",
		".svg", ".gz", ".zip", ".br", ".zst",
		".mp4", ".webm", ".mov", ".mkv", ".mp3", ".wav", ".ogg", ".flac",
		".woff", ".woff2", ".ttf", ".otf", ".pdf":
		return true
	}
	return false
}

// isRawAPIRoute matches the endpoints under /api that stream file bytes or
// archives. Their listings and JSON siblings (/api/files/photos, search,
// /api/shares/<token>/children) are compressible, so the whole /api/files/
// and /api/shares/ prefixes are no longer skipped wholesale.
func isRawAPIRoute(p string) bool {
	if !strings.HasPrefix(p, "/api/") {
		return false
	}
	return strings.HasSuffix(p, "/preview") ||
		strings.HasSuffix(p, "/download") ||
		strings.HasSuffix(p, "/download-zip")
}
