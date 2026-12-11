package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/yuarcloud/yuarcloud/internal/imageproc"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/storage"
)

// maxThumbSourceBytes caps the original this endpoint will decode. Past it the
// compressed bytes alone are a large share of the host's memory and the decoded
// bitmap is several times that; the fallback is to stream the original, which
// is what the preview endpoint did before any of this existed.
const maxThumbSourceBytes = 80 << 20 // 80 MiB

// maxConcurrentRenders bounds how many previews decode at once. Every other
// self-hosted front end caps this (Nextcloud's preview_concurrency_new, oCIS's
// THUMBNAILS_MAX_CONCURRENT_REQUESTS) for the same reason: one decode is cheap,
// a folder of them at once is not.
//
// The cap is two rather than four because it multiplies imageproc.MaxSourcePixels:
// 2 × 64 MP × 4 bytes is about 512 MB of decoded bitmap in the worst case, which
// a small appliance can absorb. Thumbnails are lazy and cached, so the lower
// ceiling costs little in practice.
const maxConcurrentRenders = 2

// previewCacheRetention is how long a generated preview is kept during a sweep.
// A preview is regenerated on demand, so an entry older than this is only ever
// costing disk.
const previewCacheRetention = 30 * 24 * time.Hour

// previewSweepInterval throttles the sweep. It runs opportunistically on a
// cache write at most this often, so there is no background job whose lifetime
// has to be owned elsewhere.
const previewSweepInterval = time.Hour

// ThumbService renders and caches downscaled image previews.
//
// A nil *ThumbService is valid and means "unavailable": ServeThumb returns
// false and the caller streams the original instead. That keeps the feature
// off — as it is in every test that does not opt in — without a second code
// path through the handler.
type ThumbService struct {
	store    storage.StorageBackend
	dir      string
	renderer *imageproc.Renderer
	// lastSweep holds the unix-nanosecond time of the last cache sweep. Read
	// and swapped without a lock; 0 means "never swept".
	lastSweep atomic.Int64
}

// DefaultPreviewCacheDir is where generated previews live: a sibling of the
// trash and chunk directories under the storage root, carrying the same
// InternalPrefix so no listing and no client path can reach it. Keeping it on
// the storage volume means it travels with the files, and is excluded from any
// backup that already excludes the other server directories.
func DefaultPreviewCacheDir(storageRoot string) string {
	return filepath.Join(storageRoot, storage.InternalPrefix+"-previews")
}

// NewThumbService prepares the cache directory. An empty cacheDir or a nil
// store disables the service and returns (nil, nil).
func NewThumbService(store storage.StorageBackend, cacheDir string) (*ThumbService, error) {
	if cacheDir == "" || store == nil {
		return nil, nil
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create preview cache: %w", err)
	}
	concurrency := runtime.GOMAXPROCS(0)
	if concurrency > maxConcurrentRenders {
		concurrency = maxConcurrentRenders
	}
	return &ThumbService{
		store:    store,
		dir:      cacheDir,
		renderer: imageproc.NewRenderer(concurrency),
	}, nil
}

// ServeThumb answers with a downscaled preview when it can, and reports whether
// it handled the request. A false return leaves the response untouched, so the
// caller falls back to serveInline — this is best-effort, and any decode
// failure degrades to the original rather than to an error.
//
// The second result is the capture time read from the source on a fresh
// render (nil on a cache hit or when the source carries no EXIF), so the
// caller can persist it without reading the file a second time.
func (s *ThumbService) ServeThumb(c *gin.Context, file *model.File, width int, cacheable bool) (bool, *time.Time) {
	if s == nil || s.renderer == nil || file == nil || file.IsDir {
		return false, nil
	}
	if !imageproc.Supported(file.MimeType) {
		return false, nil
	}
	width = imageproc.NormalizeWidth(width)
	if width == 0 || file.Size > maxThumbSourceBytes {
		return false, nil
	}
	// Snap to a fixed tier so the cache holds a handful of sizes per image
	// rather than one file per requested width.
	width = imageproc.ClosestWidth(width)

	outMime := imageproc.OutputMime(file.MimeType)
	data, err := os.ReadFile(s.cachePath(file, width, outMime))
	var taken *time.Time
	if err != nil {
		rendered, renderedMime, renderedTaken, rerr := s.render(c.Request.Context(), file, width)
		if rerr != nil {
			return false, nil
		}
		data, outMime = rendered, renderedMime
		taken = renderedTaken
		s.writeCache(file, width, outMime, data)
	}

	c.Header("Content-Type", outMime)
	c.Header("Content-Disposition", contentDisposition("inline", file.Name))
	c.Header("X-Content-Type-Options", "nosniff")
	allowClientCache(c, cacheable)
	// ServeContent derives Last-Modified from modtime and answers
	// If-Modified-Since and Range on its own — which is what keeps a repeat
	// open cheap even past the browser's max-age.
	http.ServeContent(c.Writer, c.Request, file.Name, file.UpdatedAt, bytes.NewReader(data))
	return true, taken
}

func (s *ThumbService) render(ctx context.Context, file *model.File, width int) ([]byte, string, *time.Time, error) {
	reader, err := s.store.Read(ctx, file.Path)
	if err != nil {
		return nil, "", nil, err
	}
	defer reader.Close() //nolint:errcheck
	// file.Size is only a hint: an adopted or migrated row can understate the
	// bytes actually on disk, and Render buffers the whole source in memory.
	// Cap the read at the same limit ServeThumb trusts, plus one byte, so an
	// over-limit source is bounded and fails the decode instead of being read
	// into memory in full.
	return s.renderer.RenderWithTakenAt(io.LimitReader(reader, maxThumbSourceBytes+1), file.MimeType, width)
}

// cachePath keys a preview on the file, the requested width, and the source's
// size and mtime. A re-upload changes those last two, so a preview of the old
// bytes stops being found and is regenerated rather than served.
func (s *ThumbService) cachePath(file *model.File, width int, mime string) string {
	ext := "jpg"
	if mime == "image/png" {
		ext = "png"
	}
	name := fmt.Sprintf("%d_%d_%d.%s", width, file.Size, file.UpdatedAt.Unix(), ext)
	return filepath.Join(s.dir, file.ID.String(), name)
}

// writeCache stores a freshly rendered preview and clears this width's older
// entries for the same file, so editing a file does not accumulate one preview
// per version.
func (s *ThumbService) writeCache(file *model.File, width int, mime string, data []byte) {
	path := s.cachePath(file, width, mime)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}

	tmp, err := os.CreateTemp(dir, ".partial-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()        //nolint:errcheck
		os.Remove(tmpName) //nolint:errcheck
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName) //nolint:errcheck
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName) //nolint:errcheck
		return
	}

	base := filepath.Base(path)
	prefix := strconv.Itoa(width) + "_"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == base || !strings.HasPrefix(name, prefix) {
			continue
		}
		os.Remove(filepath.Join(dir, name)) //nolint:errcheck
	}

	s.maybeSweep()
}

// maybeSweep drops previews that have outlived previewCacheRetention, at most
// once per previewSweepInterval. It runs off a cache write rather than a
// background goroutine so the cache stays self-limiting the same way the rate
// limiter does — no job to start, drain or stop.
func (s *ThumbService) maybeSweep() {
	now := time.Now()
	last := s.lastSweep.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < previewSweepInterval {
		return
	}
	// One writer wins the interval; the rest return without walking.
	if !s.lastSweep.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	s.sweep(now)
}

// sweep walks each file's cache directory and removes entries older than the
// retention window, plus the directory itself once it is empty. Scoped to the
// preview cache: it never touches the storage root, the trash or the chunks.
func (s *ThumbService) sweep(now time.Time) {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-previewCacheRetention)
	for _, entry := range files {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(s.dir, entry.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		remaining := 0
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			if info.ModTime().Before(cutoff) {
				os.Remove(filepath.Join(dir, e.Name())) //nolint:errcheck
				continue
			}
			remaining++
		}
		if remaining == 0 {
			os.Remove(dir) //nolint:errcheck
		}
	}
}

// previewWidth reads the ?w= hint, returning 0 when it is absent or outside the
// supported range. A 0 leaves the request to serveInline.
func previewWidth(raw string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	return imageproc.NormalizeWidth(n)
}
