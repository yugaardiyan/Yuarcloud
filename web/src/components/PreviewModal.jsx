import { useState, useEffect, useCallback, useMemo } from 'react'
import { createPortal } from 'react-dom'
import {
  X, Download, ChevronLeft, ChevronRight, FileWarning, Share2,
} from 'lucide-react'
import { KIND, kindOf, canPreview, formatSize, previewGroupOf, GROUP_LABEL, GROUP_SINGULAR } from '../utils/fileType'

const SINGULAR_GROUP_LABEL = GROUP_SINGULAR
import { fileApi } from '../utils/api'
import { cachedPreviewToken, rememberPreviewToken, warmPreviewToken } from '../utils/previewToken'
import { PREVIEW_WIDTH, warmAdjacentImages } from '../utils/previewWarm'
import { claimKeyboard } from '../utils/keyboardOwner'
import ImageViewer from './preview/ImageViewer'
import VideoPlayer from './preview/VideoPlayer'
import { TextViewer, SheetViewer, DocViewer, UnsupportedPreview } from './preview/ParsedViewers'
import ShareModal from './ShareModal'

/**
 * The viewer every file opens in.
 *
 * Three things it has to get right:
 *
 *   - A file the browser cannot render must still land somewhere useful, so
 *     there is no dead end: the fallback states explain why and keep the
 *     download button in reach.
 *   - Navigation must not fight the browser. Escape, the arrow keys and the
 *     media player's own shortcuts all live in the same document, so keys are
 *     swallowed only when the viewer is open and only when nothing inside
 *     wants them (a text selection, a focused control).
 *   - The media URL changes when the item changes, but not on every open: a
 *     preview token is kept for the file it was minted for, so reopening an
 *     image reuses the same URL and the browser's copy of the bytes.
 */

// Moved above the component: it is read inside a useMemo, so the runtime was
// fine either way, but a module-level table belongs with the module's other
// tables rather than 230 lines below its first reader.
const KIND_LABEL = {
  [KIND.IMAGE]: 'Image',
  [KIND.VIDEO]: 'Video',
  [KIND.AUDIO]: 'Audio',
  [KIND.PDF]: 'PDF document',
  [KIND.TEXT]: 'Text',
  [KIND.SHEET]: 'Spreadsheet',
  [KIND.DOC]: 'Document',
  [KIND.ARCHIVE]: 'Archive',
  [KIND.BINARY]: 'File',
}

export default function PreviewModal({
  item, items, onNavigate, onClose, onDownload,
  // Overrides so the viewer can be pointed at a source other than the signed-in
  // user's own files — the share page passes the public /api/shares/... URLs,
  // which need no token because the share token in the path is the credential.
  streamUrlFor = fileApi.previewUrl,
  fetchUrlFor = fileApi.previewBlobUrl,
  // Share the page skips the token exchange entirely.
  needsPreviewToken = true,
  // Whether the viewer offers to create a share link. The public share page
  // turns this off: its visitor has no account to create one with.
  canShare = true,
  // Width of the listing thumbnail already loaded for this file. Showing it
  // while the sharp preview renders keeps the viewer from flashing empty.
  placeholderWidth = 0,
}) {
  const kind = kindOf(item)

  const [shareOpen, setShareOpen] = useState(false)

  const prev = useCallback(() => onNavigate(-1), [onNavigate])
  const next = useCallback(() => onNavigate(1), [onNavigate])

  // Media elements need a real URL in the src attribute, but the session token
  // must not travel there. Exchange it for a five-minute, single-file preview
  // token first; until that lands there is nothing to put in the src.
  //
  // The token is remembered per file rather than discarded with the viewer.
  // Re-minting one on every open added a round trip before the image could
  // even start loading, and it changed the URL, so the browser could not reuse
  // the bytes it already had.
  const [tokenState, setTokenState] = useState(null) // { id, token }
  const [tokenError, setTokenError] = useState(null)

  // Reading the cache during render means a reopened file has its URL on the
  // first paint instead of flashing "Loading..." while an effect asks for a
  // token it already holds. The id check also stops the previous file's token
  // from being paired with the new file for a frame.
  const previewToken = useMemo(() => {
    if (!needsPreviewToken || !item?.id) return null
    if (tokenState && tokenState.id === item.id) return tokenState.token
    return cachedPreviewToken(item.id)
  }, [item?.id, needsPreviewToken, tokenState])

  // Claim the keyboard for as long as the viewer is on screen.
  //
  // Document-level shortcuts elsewhere guard against acting while a surface is
  // open, and they used to do it by querying a hardcoded list of overlay class
  // names. This one was never in that list, so Drive's Delete key fired through
  // the viewer and offered to trash the current selection. Claiming on mount
  // means a shortcut asks "is anything open?" rather than knowing what.
  useEffect(() => {
    const release = claimKeyboard('preview')
    return release
  }, [])

  useEffect(() => {
    if (!needsPreviewToken || !item?.id) {
      setTokenError(null)
      return undefined
    }

    const fileId = item.id
    // Already in hand: asking again would only add latency and move the URL.
    if (cachedPreviewToken(fileId)) {
      setTokenError(null)
      return undefined
    }

    let cancelled = false
    setTokenError(null)

    fileApi.previewToken(fileId)
      .then((res) => {
        if (cancelled) return
        const token = res.data?.token
        if (!token) return
        rememberPreviewToken(fileId, token, res.data?.expires_in)
        setTokenState({ id: fileId, token })
      })
      .catch((err) => {
        if (cancelled) return
        setTokenError(err.response?.data?.error || 'Could not open this file for preview')
      })

    return () => { cancelled = true }
  }, [item?.id, needsPreviewToken])

  // Paging through a series should not pay a token round trip per file. Warm
  // the neighbours while the current one is on screen; each is a small request
  // and the cache keeps it from repeating until it nears expiry.
  useEffect(() => {
    if (!needsPreviewToken || !item?.id || !items || items.length < 2) return
    const at = items.findIndex((f) => f.id === item.id)
    if (at < 0) return
    warmPreviewToken(items[at - 1]?.id)
    warmPreviewToken(items[at + 1]?.id)
  }, [item?.id, items, needsPreviewToken])

  // Warm neighbours after the current image shows so paging has the sharp copy
  // ready; the public share page uses credential-free URLs and skips this path.
  const warmNeighbours = useCallback(() => {
    if (!needsPreviewToken) return
    warmAdjacentImages(item, items)
  }, [item, items, needsPreviewToken])

  const meta = useMemo(() => ({
    name: item?.name,
    size: formatSize(item?.size),
    kindLabel: KIND_LABEL[kind] || 'File',
    ext: item?.is_dir ? '' : (item?.name || '').split('.').pop()?.toUpperCase() || '',
  }), [item?.name, item?.size, item?.is_dir, kind])

  // `items` is already narrowed to the open file's series by the caller, so
  // the arrows only ever move within one kind. With a single member there is
  // nowhere to go and the counter is dropped along with them.
  const position = items?.findIndex((f) => f.id === item?.id) ?? -1
  const series = useMemo(() => {
    if (!items || items.length < 2 || position < 0) return null
    const group = previewGroupOf(item)
    if (!group) return null
    return {
      // Tooltips read "Next image", not "Next images".
      singular: SINGULAR_GROUP_LABEL[group] || GROUP_LABEL[group],
      total: items.length,
      at: position + 1,
    }
  }, [items, position, item])

  // Just the position, not "Music 3 of 6": the kind is already named at the
  // front of the line ("Audio", "Image"), so the group word only repeated it.
  const seriesLabel = series ? `${series.at} of ${series.total}` : null

  // The signed-in viewer waits for the short-lived preview token because the
  // session token must not travel in a src attribute. A caller that already
  // has a credential-free URL (the share page) says so with
  // needsPreviewToken=false; its source is ready immediately. Before this,
  // that caller still waited for a token that never arrived, so images, PDFs,
  // video and audio sat on "Loading…" forever.
  const streamUrl = !item
    ? null
    : needsPreviewToken
      ? (previewToken ? streamUrlFor(item, previewToken, PREVIEW_WIDTH) : null)
      : streamUrlFor(item, undefined, PREVIEW_WIDTH)
  const placeholderUrl = !item || kind !== KIND.IMAGE || !placeholderWidth
    ? null
    : needsPreviewToken
      ? (previewToken ? streamUrlFor(item, previewToken, placeholderWidth) : null)
      : streamUrlFor(item, undefined, placeholderWidth)
  const blobUrl = item ? fetchUrlFor(item) : null

  useEffect(() => {
    const onKey = (e) => {
      // The share dialog opens over the viewer and owns the keyboard while it
      // is up. Without this guard one Escape would close both, and an arrow key
      // aimed at the dialog would page the file behind it.
      if (shareOpen) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onClose()
        return
      }
      // Never steal keys from a focused control inside the viewer.
      const tag = e.target?.tagName
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || e.target?.isContentEditable) {
        if (e.key !== 'Escape') return
      }

      if (e.key === 'ArrowLeft') { e.preventDefault(); prev() }
      else if (e.key === 'ArrowRight') { e.preventDefault(); next() }
    }

    // Capture phase so the Drive's own arrow/Enter shortcuts do not fire.
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [onClose, prev, next, shareOpen])

  // A directory has nothing to render, and a preview URL for one would 400.
  // Drive already filters these out of the navigation list; this is the
  // backstop for any other caller.
  if (!item || item.is_dir) return null

  return (
    <>
      {createPortal(
        <div className="preview-overlay" onClick={onClose} role="dialog" aria-modal="true" aria-label={item.name}>
          <div className="preview-shell" onClick={(e) => e.stopPropagation()}>

            <header className="preview-header">
              <div className="preview-title">
                <span className="preview-title-name" title={item.name}>{item.name}</span>
                <span className="preview-title-meta">
                  {meta.kindLabel}{meta.ext && meta.ext !== meta.kindLabel ? ` · ${meta.ext}` : ''} · {meta.size}
                  {/* Only worth showing when the arrows are actually there. */}
                  {seriesLabel && <span className="preview-title-series"> · {seriesLabel}</span>}
                </span>
              </div>

              <div className="preview-actions">
                {/* Navigation lives in the header, not floating over the body.
                    A video fills the whole area edge to edge, so overlaid arrows
                    sat on top of the picture itself. Here they cannot overlap
                    anything, for any format. */}
                {series && (
                  <div className="preview-pager">
                    <button
                      className="preview-nav"
                      onClick={prev}
                      title={series.at > 1 ? `Previous ${series.singular}` : 'First in this series'}
                      aria-label={`Previous ${series.singular}`}
                      disabled={series.at <= 1}
                    >
                      <ChevronLeft size={17} />
                    </button>
                    <button
                      className="preview-nav"
                      onClick={next}
                      title={series.at < series.total ? `Next ${series.singular}` : 'Last in this series'}
                      aria-label={`Next ${series.singular}`}
                      disabled={series.at >= series.total}
                    >
                      <ChevronRight size={17} />
                    </button>
                  </div>
                )}

                {/* Download and Share are the two things a viewer does with the
                    file it is showing, so they travel in one capsule rather
                    than as two lone pills. */}
                <div className="preview-capsule">
                  <button
                    type="button"
                    className="preview-capsule-btn"
                    onClick={() => onDownload(item)}
                    title="Download"
                    aria-label="Download"
                  >
                    <Download size={16} />
                  </button>
                  {canShare && (
                    <button
                      type="button"
                      className="preview-capsule-btn"
                      onClick={() => setShareOpen(true)}
                      title="Share"
                      aria-label="Share"
                    >
                      <Share2 size={16} />
                    </button>
                  )}
                </div>
                <button className="preview-action preview-action-close" onClick={onClose} title="Close" aria-label="Close preview">
                  <X size={18} />
                </button>
              </div>
            </header>

            <div className="preview-body">
              {tokenError ? (
                <div className="preview-fallback">
                  <FileWarning size={28} />
                  <p>{tokenError}</p>
                </div>
              ) : (
                <PreviewBody
                  item={item}
                  kind={kind}
                  streamUrl={streamUrl}
                  placeholderUrl={placeholderUrl}
                  blobUrl={blobUrl}
                  viewable={canPreview(item)}
                  streamPending={!streamUrl}
                  onPage={onNavigate}
                  canPage={!!series}
                  onImageLoaded={warmNeighbours}
                />
              )}
            </div>
          </div>
        </div>,
        document.body
      )}

      {/* Sits outside the overlay's tree: a click inside the dialog would
          otherwise bubble to the overlay's close handler and shut the viewer
          too. It portals itself to the body, lifted above the viewer's layer. */}
      {shareOpen && (
        <ShareModal
          fileId={item.id}
          fileIds={[item.id]}
          fileName={item.name}
          zIndex={1200}
          onClose={() => setShareOpen(false)}
        />
      )}
    </>
  )
}

function PreviewBody({ item, kind, streamUrl, placeholderUrl, blobUrl, viewable, streamPending, onPage, canPage, onImageLoaded }) {
  if (!viewable) return <UnsupportedPreview item={item} />

  // Only the media elements need the tokenised URL, so only they wait for it.
  // The parsed viewers fetch with a header and can start right away.
  switch (kind) {
    case KIND.IMAGE:
      if (streamPending) return <div className="preview-loading">Loading…</div>
      return <ImageViewer src={streamUrl} placeholderSrc={placeholderUrl} alt={item.name} canPage={canPage} onPage={onPage} onImageLoaded={onImageLoaded} />

    case KIND.VIDEO:
      if (streamPending) return <div className="preview-loading">Loading…</div>
      return <VideoPlayer src={streamUrl} title={item.name} canPage={canPage} onPage={onPage} />;

    case KIND.AUDIO:
      if (streamPending) return <div className="preview-loading">Loading…</div>
      return (
        <div className="preview-audio">
          <div className="preview-audio-disc" aria-hidden="true" />
          <p className="preview-audio-name">{item.name}</p>
          <audio className="preview-audio-el" src={streamUrl} controls preload="metadata" />
        </div>
      )

    case KIND.PDF:
      if (streamPending) return <div className="preview-loading">Loading…</div>
      // The browser's own PDF viewer, fed from the Range-capable endpoint.
      return <iframe className="preview-pdf" src={streamUrl} title={item.name} />;

    case KIND.TEXT:
      return <TextViewer url={blobUrl} />;

    case KIND.SHEET:
      return <SheetViewer url={blobUrl} />;

    case KIND.DOC:
      return <DocViewer url={blobUrl} />;

    default:
      return <UnsupportedPreview item={item} />
  }
}