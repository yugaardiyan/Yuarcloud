import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Heart, ImageOff, RefreshCw, Trash2 } from 'lucide-react'
import toast from 'react-hot-toast'
import { fileApi, apiError } from '../utils/api'
import { previewGroupOf } from '../utils/fileType'
import { cancelImagePreviewWarm, scheduleImagePreviewWarm, warmImagePreview } from '../utils/previewWarm'
import { useFiles } from '../context/FileContext'
import FileThumb from '../components/FileThumb'
import PreviewModal from '../components/PreviewModal'

/**
 * The photo timeline.
 *
 * Every image and video in the caller's home, newest capture first. There is no
 * album table by design: a folder is an album, so this view only has to order
 * by capture time and offer the star.
 *
 * Capture time comes from the server (EXIF, written when a thumbnail is first
 * rendered). Where it is unknown the file's own UpdatedAt takes its place, so a
 * photo without EXIF still lands in the stream instead of falling off the end.
 */

const PAGE = 120
const TILE_WIDTH = 256
const MEMORY_WIDTH = 128

// The capture day a tile belongs to, read as a string rather than through Date:
// EXIF has no timezone, and letting the browser apply its own would push a
// 23:30 shot onto the next day for anyone east of where it was taken.
function dayOf(item) {
  const stamp = item.taken_at || item.updated_at || ''
  return stamp.slice(0, 10)
}

// A day key ("2026-12-11") as a readable heading. Built from the parts so the
// local calendar day is the one that was stored, with no offset applied twice.
function dayLabel(key) {
  const [y, m, d] = key.split('-').map(Number)
  if (!y || !m || !d) return 'Undated'
  return new Date(y, m - 1, d).toLocaleDateString('en-GB', {
    day: 'numeric',
    month: 'long',
    year: 'numeric',
  })
}

// The rows arrive already ordered, so grouping only has to start a new section
// when the day changes.
function groupByDay(items) {
  const groups = []
  let current = null
  for (const item of items) {
    const day = dayOf(item)
    if (!current || current.day !== day) {
      current = { day, items: [] }
      groups.push(current)
    }
    current.items.push(item)
  }
  return groups
}

function PhotoTile({ item, busy, onOpen, onToggleFavorite, onRemove }) {
  // A row the server could not find on disk: no image to open, no thumbnail
  // coming. The tile keeps one action, removing the dead row.
  if (item.missing) {
    return (
      <div className="photo-tile" data-missing="true">
        <FileThumb item={item} width={TILE_WIDTH} />
        <span className="photo-missing-label">File missing</span>
        <button
          type="button"
          className="photo-remove"
          disabled={busy}
          aria-label={`Remove ${item.name} from the library`}
          onClick={onRemove}
        >
          <span className="photo-favorite-dot">
            <Trash2 size={15} />
          </span>
        </button>
      </div>
    )
  }
  return (
    <div className="photo-tile">
      <button
        type="button"
        className="photo-open"
        onClick={onOpen}
        onPointerEnter={(e) => { if (e.pointerType === 'mouse') scheduleImagePreviewWarm(item) }}
        onPointerLeave={cancelImagePreviewWarm}
        onPointerDown={(e) => { if (e.button === 0) warmImagePreview(item) }}
        aria-label={`Open ${item.name}`}
      >
        <FileThumb item={item} width={TILE_WIDTH} />
      </button>
      <button
        type="button"
        className="photo-favorite"
        data-on={item.is_favorite || undefined}
        disabled={busy}
        aria-pressed={Boolean(item.is_favorite)}
        aria-label={item.is_favorite ? `Remove ${item.name} from favorites` : `Add ${item.name} to favorites`}
        onClick={onToggleFavorite}
      >
        <span className="photo-favorite-dot">
          <Heart size={15} fill={item.is_favorite ? 'currentColor' : 'none'} />
        </span>
      </button>
    </div>
  )
}

export default function Photos() {
  const navigate = useNavigate()
  const { downloadItem } = useFiles()

  const [filter, setFilter] = useState('all')
  const [items, setItems] = useState([])
  const [hasMore, setHasMore] = useState(false)
  const [loading, setLoading] = useState(true)
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState(null)
  const [moreError, setMoreError] = useState(null)
  const [memories, setMemories] = useState([])
  const [previewId, setPreviewId] = useState(null)
  const [previewThumbWidth, setPreviewThumbWidth] = useState(TILE_WIDTH)
  const [busyFavorites, setBusyFavorites] = useState(() => new Set())
  const [busyRemoves, setBusyRemoves] = useState(() => new Set())

  const scrollRef = useRef(null)
  const sentinelRef = useRef(null)
  // Every request carries a number; when a newer one starts, an older response
  // is dropped instead of appending a page that is no longer current.
  const requestId = useRef(0)

  const loadPage = useCallback(
    async (offset, replace) => {
      const id = ++requestId.current
      if (replace) {
        setLoading(true)
        setError(null)
        setMoreError(null)
      } else {
        setLoadingMore(true)
        setMoreError(null)
      }
      try {
        const res = await fileApi.photos({ limit: PAGE, offset, filter })
        if (id !== requestId.current) return
        const files = res.data?.files || []
        setItems((prev) => (replace ? files : prev.concat(files)))
        setHasMore(Boolean(res.data?.has_more))
        setMoreError(null)
      } catch (err) {
        if (id !== requestId.current) return
        // A failed next page must not wipe the pages already on screen.
        if (replace) {
          setError(apiError(err, 'Could not load your photos.'))
          setItems([])
        } else {
          setMoreError(apiError(err, 'Could not load more photos.'))
        }
      } finally {
        if (id === requestId.current) {
          setLoading(false)
          setLoadingMore(false)
        }
      }
    },
    [filter],
  )

  // A filter change is a fresh list: clear, then load page one.
  useEffect(() => {
    requestId.current += 1
    setItems([])
    setHasMore(false)
    setLoadingMore(false)
    setMoreError(null)
    setPreviewId(null)
    loadPage(0, true)
  }, [loadPage])

  // The memories strip is a bonus; if it fails the timeline still works.
  useEffect(() => {
    let cancelled = false
    fileApi
      .memories()
      .then((res) => {
        if (!cancelled) setMemories(res.data?.groups || [])
      })
      .catch(() => {
        if (!cancelled) setMemories([])
      })
    return () => {
      cancelled = true
    }
  }, [])

  // Load the next page when the sentinel scrolls near. The button beneath it is
  // the manual path, so this also works without IntersectionObserver.
  useEffect(() => {
    const el = sentinelRef.current
    if (!el || !hasMore || loading || loadingMore || moreError) return undefined
    if (typeof IntersectionObserver === 'undefined') return undefined
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          loadPage(items.length, false)
        }
      },
      { root: scrollRef.current, rootMargin: '600px' },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [hasMore, loading, loadingMore, moreError, items.length, loadPage])

  const groups = useMemo(() => groupByDay(items), [items])

  // Memories can be years older than anything loaded in the timeline pages, so
  // the viewer has to be able to find an item outside `items`.
  const memoryFiles = useMemo(
    () => memories.flatMap((group) => group.files || []),
    [memories],
  )
  const timelinePreviewItem = previewId ? items.find((f) => f.id === previewId) : null
  const previewItem = timelinePreviewItem
    || (previewId ? memoryFiles.find((f) => f.id === previewId) : null)
    || null
  const previewGroup = useMemo(() => previewGroupOf(previewItem), [previewItem])
  // Page within the open file's own series, the same rule the drive viewer
  // uses: arrows step photo to photo, film to film. A memory opened from
  // outside the loaded timeline stands alone instead of pointing at a negative
  // index.
  const previewFiles = useMemo(() => {
    if (!previewGroup) return previewItem ? [previewItem] : []
    if (!timelinePreviewItem) return previewItem ? [previewItem] : []
    // Missing rows are not steppable: they never open, so the arrows skip them.
    return items.filter((f) => !f.is_dir && !f.missing && previewGroupOf(f) === previewGroup)
  }, [items, previewGroup, previewItem, timelinePreviewItem])
  const previewIndex = previewId ? previewFiles.findIndex((f) => f.id === previewId) : -1
  const stepPreview = useCallback(
    (delta) => {
      const next = previewFiles[previewIndex + delta]
      if (next) setPreviewId(next.id)
    },
    [previewFiles, previewIndex],
  )

  const toggleFavorite = useCallback(
    async (item) => {
      const next = !item.is_favorite
      setBusyFavorites((prev) => new Set(prev).add(item.id))
      setItems((prev) => prev.map((f) => (f.id === item.id ? { ...f, is_favorite: next } : f)))
      try {
        await fileApi.setFavorite(item.id, next)
        // In the favorites view an unstarred photo no longer belongs here.
        if (filter === 'favorites' && !next) {
          setItems((prev) => prev.filter((f) => f.id !== item.id))
        }
      } catch (err) {
        // The server is the source of truth; put the star back on failure.
        setItems((prev) => prev.map((f) => (f.id === item.id ? { ...f, is_favorite: !next } : f)))
        toast.error(apiError(err, 'Could not update favorite.'))
      } finally {
        setBusyFavorites((prev) => {
          const nextBusy = new Set(prev)
          nextBusy.delete(item.id)
          return nextBusy
        })
      }
    },
    [filter],
  )

  // The bytes are already gone, so this deletes the row outright rather than
  // moving a file to the trash. The tile leaves the list on success.
  const removeMissing = useCallback(async (item) => {
    setBusyRemoves((prev) => new Set(prev).add(item.id))
    try {
      await fileApi.remove(item.id, true)
      setItems((prev) => prev.filter((f) => f.id !== item.id))
    } catch (err) {
      // Leave the tile in place; the server is the source of truth.
      toast.error(apiError(err, 'Could not remove this file.'))
    } finally {
      setBusyRemoves((prev) => {
        const next = new Set(prev)
        next.delete(item.id)
        return next
      })
    }
  }, [])

  // The memories rail only ever shows what it can draw; a missing capture would
  // be a broken frame with nothing to open.
  const memoriesShown = useMemo(
    () =>
      memories
        .map((group) => ({ ...group, files: group.files.filter((f) => !f.missing) }))
        .filter((group) => group.files.length > 0),
    [memories],
  )

  return (
    <div className="photos-page">
      <div className="drive-shell">
        <div className="drive-content photos-content" ref={scrollRef}>
          <div className="photos-filters" role="group" aria-label="Filter photos">
            <button
              type="button"
              className="photos-filter"
              data-active={filter === 'all' || undefined}
              aria-pressed={filter === 'all'}
              onClick={() => setFilter('all')}
            >
              All photos
            </button>
            <button
              type="button"
              className="photos-filter"
              data-active={filter === 'favorites' || undefined}
              aria-pressed={filter === 'favorites'}
              onClick={() => setFilter('favorites')}
            >
              <Heart size={14} /> Favorites
            </button>
          </div>

          {memoriesShown.length > 0 && (
            <section className="memories" aria-label="On this day">
              <h2 className="memories-title">On this day</h2>
              <div className="memories-rail">
                {memoriesShown.map((group) => (
                  <div className="memory-group" key={group.year}>
                    <div className="memory-year">{group.year}</div>
                    <div className="memory-items">
                      {group.files.map((item) => (
                        <button
                          key={item.id}
                          type="button"
                          className="memory-item"
                          onClick={() => {
                            setPreviewThumbWidth(MEMORY_WIDTH)
                            setPreviewId(item.id)
                          }}
                          onPointerEnter={(e) => { if (e.pointerType === 'mouse') scheduleImagePreviewWarm(item) }}
                          onPointerLeave={cancelImagePreviewWarm}
                          onPointerDown={(e) => { if (e.button === 0) warmImagePreview(item) }}
                          aria-label={`Open ${item.name}, ${group.year}`}
                        >
                          <FileThumb item={item} width={MEMORY_WIDTH} />
                        </button>
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            </section>
          )}

          {loading ? (
            <div className="photos-grid" aria-hidden="true">
              {Array.from({ length: 18 }).map((_, i) => (
                <div className="photo-skeleton" key={i} />
              ))}
            </div>
          ) : error ? (
            <div className="empty-state">
              <ImageOff className="empty-state-icon" size={56} />
              <h3 className="empty-state-title">Could not load your photos</h3>
              <p className="empty-state-text">{error}</p>
              <button
                className="btn btn-secondary"
                onClick={() => loadPage(0, true)}
                style={{ marginTop: 16 }}
              >
                <RefreshCw size={16} /> Try again
              </button>
            </div>
          ) : items.length === 0 ? (
            <div className="empty-state">
              <ImageOff className="empty-state-icon" size={56} />
              <h3 className="empty-state-title">
                {filter === 'favorites' ? 'No favorites yet' : 'No photos yet'}
              </h3>
              <p className="empty-state-text">
                {filter === 'favorites'
                  ? 'Star the photos you want to keep close and they will collect here.'
                  : 'Images and videos you upload to My Cloud appear here, newest first.'}
              </p>
              {filter === 'favorites' ? (
                <button
                  className="btn btn-secondary"
                  onClick={() => setFilter('all')}
                  style={{ marginTop: 16 }}
                >
                  Show all photos
                </button>
              ) : (
                <button
                  className="btn btn-primary"
                  onClick={() => navigate('/cloud')}
                  style={{ marginTop: 16 }}
                >
                  Go to My Cloud
                </button>
              )}
            </div>
          ) : (
            <div className="photos-timeline">
              {groups.map((group) => (
                <section className="photo-day" key={group.day}>
                  <h2 className="photo-day-label">{dayLabel(group.day)}</h2>
                  <div className="photos-grid">
                    {group.items.map((item) => (
                      <PhotoTile
                        key={item.id}
                        item={item}
                        busy={busyFavorites.has(item.id) || busyRemoves.has(item.id)}
                        onOpen={() => {
                          setPreviewThumbWidth(TILE_WIDTH)
                          setPreviewId(item.id)
                        }}
                        onToggleFavorite={() => toggleFavorite(item)}
                        onRemove={() => removeMissing(item)}
                      />
                    ))}
                  </div>
                </section>
              ))}

              {hasMore && (
                <div ref={sentinelRef} className="photos-sentinel">
                  {moreError && (
                    <p className="empty-state-text" style={{ marginBottom: 8 }}>{moreError}</p>
                  )}
                  <button
                    type="button"
                    className="btn btn-secondary"
                    onClick={() => loadPage(items.length, false)}
                    disabled={loadingMore}
                  >
                    {loadingMore ? 'Loading…' : moreError ? 'Try again' : 'Load more'}
                  </button>
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {previewItem && (
        <PreviewModal
          item={previewItem}
          items={previewFiles}
          onNavigate={stepPreview}
          onClose={() => setPreviewId(null)}
          onDownload={downloadItem}
          placeholderWidth={previewThumbWidth}
        />
      )}
    </div>
  )
}
