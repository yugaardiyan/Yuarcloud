package handler

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yuarcloud/yuarcloud/internal/model"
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
		out = append(out, toResponse(sc, &files[i]))
	}

	c.JSON(http.StatusOK, gin.H{
		"files":    out,
		"limit":    limit,
		"offset":   offset,
		"has_more": hasMore,
	})
}

// Memories returns the media captured on today's calendar day in earlier years,
// grouped by year. It reads a bounded window of dated media and filters in Go:
// the date columns carry a timezone suffix SQLite's strftime does not parse, and
// the alternative — one indexed range query per year — is more code for a strip
// that holds a handful of images.
func (h *FileHandler) Memories(c *gin.Context) {
	sc := reqScope(c)

	var files []model.File
	if err := scoped(sc, h.db).
		Where("is_trashed = ? AND is_dir = ?", false, false).
		Where(mediaWhere).
		Where("taken_at IS NOT NULL").
		Order("taken_at DESC").
		Limit(memoriesScan).
		Find(&files).Error; err != nil {
		c.Error(err) //nolint:errcheck
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load memories"})
		return
	}

	now := time.Now()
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
			byYear[f.TakenAt.Year()] = append(byYear[f.TakenAt.Year()], toResponse(sc, f))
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
