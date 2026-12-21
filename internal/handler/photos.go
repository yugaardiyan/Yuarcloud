package handler

import (
	"context"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/imageproc"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/scope"
)

// This file is the photo timeline: the flat, newest-first view of every image
// and video in the caller's home, plus the "on this day" strip and the star.
//
// There is no album table. A folder is an album: the drive already groups files
// into folders, so the timeline only has to order by capture time and offer the
// favourites filter.

// mediaWhere matches the rows the timeline shows. MIME is the discriminator
// rather than an extension, so a misnamed file cannot pull a document into the
// grid.
const mediaWhere = "(mime_type LIKE 'image/%' OR mime_type LIKE 'video/%')"

// The timeline is ordered by capture time when it is known and by the last
// change otherwise, so a photo without EXIF still lands somewhere sensible
// instead of at the bottom.
const mediaOrder = "COALESCE(taken_at, updated_at) DESC"

// markMissing flags a row whose bytes are gone, so the timeline can say "file
// missing" rather than draw a tile that never loads. It stats only this page.
func (h *FileHandler) markMissing(ctx context.Context, f *model.File, resp *model.FileResponse) {
	if h == nil || h.storage == nil || f == nil {
		return
	}
	if ok, err := h.storage.Exists(ctx, f.Path); err == nil && !ok {
		resp.Missing = true
	}
}

// Photos returns a page of the timeline. Offset pagination is deliberate: the
// view is a scroll, the filter is set, and an offset is what the browser can
// carry across a refresh. A library large enough to make it expensive would
// want a keyset cursor, which this is not.
func (h *FileHandler) Photos(c *gin.Context) {
	sc := reqScope(c)

	limit := 200
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	offset := 0
	if raw := c.Query("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}

	q := scoped(sc, h.db).
		Where("is_trashed = ? AND is_dir = ?", false, false).
		Where(mediaWhere)
	if c.Query("filter") == "favorites" {
		q = q.Where("is_favorite = ?", true)
	}

	var files []model.File
	if err := q.
		Order(mediaOrder).
		Order("id DESC").
		Limit(limit + 1). // one extra row tells us whether a next page exists
		Offset(offset).
		Find(&files).Error; err != nil {
		c.Error(err) //nolint:errcheck
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load photos"})
		return
	}

	hasMore := len(files) > limit
	if hasMore {
		files = files[:limit]
	}

	out := make([]model.FileResponse, 0, len(files))
	for i := range files {
		resp := toResponse(sc, &files[i])
		h.markMissing(c.Request.Context(), &files[i], &resp)
		out = append(out, resp)
	}

	// Start dating old photos in the background; it never delays this response.
	h.scheduleTakenAtBackfill(sc)

	c.JSON(http.StatusOK, gin.H{
		"files":    out,
		"limit":    limit,
		"offset":   offset,
		"has_more": hasMore,
	})
}

// Memories returns the media captured on today's calendar day in earlier years,
// grouped by year. taken_at is stored as "YYYY-MM-DD HH:MM:SS±HH:MM", so the
// month-day and year are plain text slices even though SQLite's strftime does
// not parse the timezone suffix. Filtering on those slices in SQL keeps the
// bounded scan to rows that can actually match; filtering only in Go meant a
// large recent library filled the scan window and hid older years entirely.
func (h *FileHandler) Memories(c *gin.Context) {
	sc := reqScope(c)
	now := time.Now()

	var files []model.File
	if err := scoped(sc, h.db).
		Where("is_trashed = ? AND is_dir = ?", false, false).
		Where(mediaWhere).
		Where("taken_at IS NOT NULL").
		Where("substr(taken_at, 6, 5) = ?", now.Format("01-02")).
		Where("substr(taken_at, 1, 4) < ?", now.Format("2006")).
		Order("taken_at DESC").
		Limit(memoriesScan).
		Find(&files).Error; err != nil {
		c.Error(err) //nolint:errcheck
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load memories"})
		return
	}
	byYear := make(map[int][]model.FileResponse)
	years := make([]int, 0, 8)
	for i := range files {
		f := &files[i]
		if f.TakenAt == nil || f.TakenAt.Year() >= now.Year() {
			continue
		}
		// Same month and day, any earlier year.
		if f.TakenAt.Month() != now.Month() || f.TakenAt.Day() != now.Day() {
			continue
		}
		if _, seen := byYear[f.TakenAt.Year()]; !seen {
			years = append(years, f.TakenAt.Year())
		}
		if len(byYear[f.TakenAt.Year()]) < memoriesPerYear {
			resp := toResponse(sc, f)
			h.markMissing(c.Request.Context(), f, &resp)
			byYear[f.TakenAt.Year()] = append(byYear[f.TakenAt.Year()], resp)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(years)))

	groups := make([]gin.H, 0, len(years))
	for _, year := range years {
		groups = append(groups, gin.H{"year": year, "files": byYear[year]})
	}
	c.JSON(http.StatusOK, gin.H{"groups": groups})
}

// memoriesScan bounds how many dated rows the strip scans and
// memoriesPerYear caps each year's section.
const (
	memoriesScan    = 2000
	memoriesPerYear = 24
)

// favoriteRequest is the body of a favourite toggle. A pointer distinguishes
// "set to false" from "field absent".
type favoriteRequest struct {
	Favorite *bool `json:"favorite"`
}

// SetFavorite stars or unstars a file. It is a flag on the row, so it takes the
// same permission any other change to the row needs.
func (h *FileHandler) SetFavorite(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid file id"})
		return
	}
	var body favoriteRequest
	if err := c.ShouldBindJSON(&body); err != nil || body.Favorite == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "favorite must be true or false"})
		return
	}
	file, ok := h.writable(c, id, "")
	if !ok {
		return
	}
	if err := h.db.Model(&model.File{}).Where("id = ?", file.ID).
		Update("is_favorite", *body.Favorite).Error; err != nil {
		c.Error(err) //nolint:errcheck
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update favorite"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": file.ID, "is_favorite": *body.Favorite})
}

// captureTakenAt stores the capture time a thumbnail render just read. It is
// best-effort and fires once per file: the render only runs on a cache miss,
// and the `taken_at IS NULL` guard keeps a later render from overwriting it.
// Persisting here means a library uploaded before the timeline existed gets its
// dates as photos are browsed, with no backfill job to own.
func (h *FileHandler) captureTakenAt(file *model.File, taken *time.Time) {
	if taken == nil || file == nil || h.db == nil || file.TakenAt != nil {
		return
	}
	// Keep the guard and the write in one statement so two concurrent renders
	// of the same photo cannot both claim it.
	res := h.db.Model(&model.File{}).
		Where("id = ? AND taken_at IS NULL", file.ID).
		Update("taken_at", *taken)
	if res.Error != nil || res.RowsAffected == 0 {
		return
	}
	file.TakenAt = taken
}

// The lazy EXIF backfill.
//
// Capture time is normally persisted when a thumbnail is first rendered. That
// leaves one gap: a photo whose thumbnail was already cached before this
// feature existed never re-renders, so its date is never read and the timeline
// falls back to its upload time. Rather than a startup job that would stall
// boot and touch the whole library at once, the timeline nudges a small
// background pass every time it is opened. It reads only the head of each file
// — EXIF lives in the leading bytes — and remembers what it has already looked
// at, so a library with no EXIF is not re-read forever.
const (
	backfillBatch  = 40        // files read per pass
	backfillScan   = 200       // rows examined per pass
	backfillPrefix = 512 << 10 // bytes read per file; the APP1 header is at the front
)

// exifMimeWhere limits the backfill to the formats the reader understands;
// reading a PNG or a WebP would only ever come back empty.
const exifMimeWhere = "(mime_type IN ('image/jpeg', 'image/jpg', 'image/tiff', 'image/tif'))"

// takenAtBackfill is the backfill's per-handler state: the files already
// looked at, how far the scan has advanced, and whether a pass is in flight so
// overlapping visits do not stack.
type takenAtBackfill struct {
	mu        sync.Mutex
	attempted map[uuid.UUID]struct{}
	offset    int
	running   bool
}

// scheduleTakenAtBackfill launches one pass if none is running. It returns
// immediately; the pass runs on a tracked background goroutine with its own
// background context, because the request that triggered it is about to end.
func (h *FileHandler) scheduleTakenAtBackfill(sc scope.Scope) {
	if h == nil || h.db == nil || h.storage == nil {
		return
	}
	b := &h.photosBackfill
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return
	}
	b.running = true
	if b.attempted == nil {
		b.attempted = make(map[uuid.UUID]struct{})
	}
	offset := b.offset
	b.mu.Unlock()

	started := h.background.start(func() {
		defer func() {
			b.mu.Lock()
			b.running = false
			b.mu.Unlock()
		}()
		h.runTakenAtBackfill(sc, offset)
	})
	if !started {
		b.mu.Lock()
		b.running = false
		b.mu.Unlock()
	}
}

func (h *FileHandler) runTakenAtBackfill(sc scope.Scope, offset int) {
	b := &h.photosBackfill
	b.mu.Lock()
	if b.attempted == nil {
		b.attempted = make(map[uuid.UUID]struct{})
	}
	b.mu.Unlock()

	var files []model.File
	if err := scoped(sc, h.db).
		Where("is_trashed = ? AND is_dir = ?", false, false).
		Where("taken_at IS NULL").
		Where(exifMimeWhere).
		Order("updated_at DESC").
		Offset(offset).
		Limit(backfillScan).
		Find(&files).Error; err != nil {
		return
	}

	tried := 0
	for i := range files {
		if tried >= backfillBatch {
			break
		}
		f := &files[i]

		b.mu.Lock()
		_, seen := b.attempted[f.ID]
		if !seen {
			b.attempted[f.ID] = struct{}{}
		}
		b.mu.Unlock()
		if seen {
			continue
		}
		tried++

		if taken, ok := h.readTakenAt(f.Path); ok {
			// Same guard the render path uses: never overwrite a date another
			// pass already found.
			h.db.Model(&model.File{}).
				Where("id = ? AND taken_at IS NULL", f.ID).
				Update("taken_at", taken) //nolint:errcheck
		}
	}

	b.mu.Lock()
	// A short window is the end of the scan; wrap so files added since are seen
	// on the next pass.
	if len(files) < backfillScan {
		b.offset = 0
	} else {
		b.offset = offset + backfillScan
	}
	b.mu.Unlock()
}

// readTakenAt reads the head of a file and pulls its capture time, if any.
func (h *FileHandler) readTakenAt(path string) (time.Time, bool) {
	reader, err := h.storage.Read(context.Background(), path)
	if err != nil {
		return time.Time{}, false
	}
	defer reader.Close() //nolint:errcheck
	head, err := io.ReadAll(io.LimitReader(reader, backfillPrefix))
	if err != nil {
		return time.Time{}, false
	}
	return imageproc.TakenAt(head)
}
