import { useEffect, useLayoutEffect, useRef, useState, useCallback } from 'react'
import useSwipe from './useSwipe'

/**
 * Image preview driven entirely by gesture — no buttons on the image itself.
 *
 * Four gestures share one surface and must never be confused with each other:
 *
 *   - Wheel / pinch          — zoom
 *   - Drag, while zoomed in  — pan the image, because there is something
 *                              off-screen to reach
 *   - Drag, while zoomed out — page to the next image, because the whole
 *                              image is already visible and there is nothing
 *                              to pan to
 *   - Double-click / tap     — back to fit
 *
 * Pinch is the reason there are no zoom buttons. `.preview-image-stage`
 * carries `touch-action: none`, which switches off the browser's own
 * pinch-to-zoom; without a replacement, a phone or tablet could not zoom at
 * all once the buttons were gone.
 */

const MIN_ZOOM = 0.1
const MAX_ZOOM = 12

// A page slide runs long enough to read as motion and short enough that the
// next swipe still feels immediate.
const SLIDE_MS = 240
const SLIDE_EASE = 'cubic-bezier(0.22, 0.61, 0.36, 1)'
const SLIDE_TRANSITION = `transform ${SLIDE_MS}ms ${SLIDE_EASE}`

// Keep the cached thumbnail underneath until the sharp copy finishes fading in.
// A short ease-out fade stays smooth while making a cached image feel immediate.
const FADE_MS = 120
const PLACEHOLDER_HOLD_MS = FADE_MS + 30

export default function ImageViewer({ src, placeholderSrc, alt, canPage, onPage, onImageLoaded }) {
  const [zoom, setZoom] = useState(1)
  const [pan, setPan] = useState({ x: 0, y: 0 })
  const assetKey = `${src || ''}\n${placeholderSrc || ''}`
  const [loadedSrc, setLoadedSrc] = useState(null)
  const [failedSrc, setFailedSrc] = useState(null)
  const [placeholderLoadedKey, setPlaceholderLoadedKey] = useState(null)
  const [placeholderFailedKey, setPlaceholderFailedKey] = useState(null)
  const [placeholderHiddenKey, setPlaceholderHiddenKey] = useState(null)
  const loaded = loadedSrc === src
  const failed = failedSrc === src
  const placeholderLoaded = placeholderLoadedKey === assetKey
  const placeholderFailed = placeholderFailedKey === assetKey
  const placeholderHidden = placeholderHiddenKey === assetKey

  // The page currently sliding between two pictures, or null when settled.
  const [slide, setSlide] = useState(null)

  const stageRef = useRef(null)
  // The last rendered drag offset. useSwipe clears its own dx before calling
  // onNext, so the slide needs a copy of where the picture actually was.
  const swipeDx = useRef(0)

  const panning = useRef(false)
  const last = useRef({ x: 0, y: 0 })

  // Every pointer currently down, and the pinch baseline once there are two.
  const pointers = useRef(new Map())
  const pinch = useRef(null)

  // A new file must not inherit the previous file's zoom and offset.
  useEffect(() => {
    setZoom(1)
    setPan({ x: 0, y: 0 })
  }, [src])

  // Once the sharp copy has loaded, leave the placeholder underneath for the
  // duration of the crossfade and only then remove it from the DOM.
  useEffect(() => {
    if (!loaded || !placeholderSrc) return undefined
    const id = setTimeout(() => setPlaceholderHiddenKey(assetKey), PLACEHOLDER_HOLD_MS)
    return () => clearTimeout(id)
  }, [loaded, placeholderSrc, assetKey])

  const clamp = useCallback((z) => Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, z)), [])

  // Double-click / double-tap: back to fit. With the toolbar gone this is the
  // only way home from a deep zoom.
  const reset = useCallback(() => {
    setZoom(1)
    setPan({ x: 0, y: 0 })
  }, [])

  // Wheel zoom. Browsers only send deltaY, so the anchor is approximated by
  // the pointer's offset from the centre — good enough to keep the spot under
  // the cursor on screen while zooming.
  const onWheel = useCallback((e) => {
    e.preventDefault()
    const next = clamp(zoom * (e.deltaY < 0 ? 1.15 : 1 / 1.15))
    setZoom(next)
    if (next <= 1) setPan({ x: 0, y: 0 })
  }, [zoom, clamp])

  // Slide the outgoing picture out and the incoming one in. The parent swaps
  // `src` as soon as onPage runs, so the old source is kept here for the
  // duration of the transition. Without it the old picture vanished in place
  // and the new one animated from the drag offset — backwards, and abrupt.
  const page = useCallback((dir) => {
    const width = stageRef.current?.clientWidth || window.innerWidth || 1
    setSlide({ from: src, dir, width, startX: swipeDx.current, scale: zoom, phase: 'start' })
    onPage?.(dir)
  }, [src, onPage, zoom])

  const onPagePrev = useCallback(() => page(-1), [page])
  const onPageNext = useCallback(() => page(1), [page])

  const swipe = useSwipe({
    // A second finger means pinch, never a swipe. While a page is sliding the
    // next picture is still moving into place, so do not start another one.
    enabled: !!canPage && zoom <= 1 && !failed && !slide && pointers.current.size < 2,
    onPrev: onPagePrev,
    onNext: onPageNext,
  })

  swipeDx.current = swipe.dx

  // Force the browser to compute the "off to the side" start position before
  // switching to the settle state. Without the reflow both styles collapse into
  // one paint and the picture jumps instead of sliding.
  useLayoutEffect(() => {
    if (slide?.phase !== 'start') return
    void stageRef.current?.offsetWidth
    setSlide((s) => (s && s.phase === 'start' ? { ...s, phase: 'settle' } : s))
  }, [slide])

  // Retire the slide once it has finished playing.
  useEffect(() => {
    if (slide?.phase !== 'settle') return
    const id = setTimeout(() => setSlide(null), SLIDE_MS + 40)
    return () => clearTimeout(id)
  }, [slide])

  const capture = (el, id, on) => {
    try {
      if (on) el.setPointerCapture?.(id)
      else el.releasePointerCapture?.(id)
    } catch {
      /* capture is an optimisation, not a requirement */
    }
  }

  const beginPinch = () => {
    const pts = [...pointers.current.values()]
    if (pts.length < 2) return
    const [a, b] = pts
    pinch.current = {
      // Guard against a zero baseline if both fingers land on the same pixel.
      dist: Math.max(1, Math.hypot(b.x - a.x, b.y - a.y)),
      zoom,
      panX: pan.x,
      panY: pan.y,
      midX: (a.x + b.x) / 2,
      midY: (a.y + b.y) / 2,
    }
  }

  const updatePinch = () => {
    const start = pinch.current
    const pts = [...pointers.current.values()]
    if (!start || pts.length < 2) return

    const [a, b] = pts
    const dist = Math.max(1, Math.hypot(b.x - a.x, b.y - a.y))
    const next = clamp(start.zoom * (dist / start.dist))
    setZoom(next)

    // The midpoint travels too, so the image follows it — otherwise a pinch
    // would zoom about the centre of the screen while your fingers sat off to
    // one side.
    const midX = (a.x + b.x) / 2
    const midY = (a.y + b.y) / 2
    let panX = start.panX + (midX - start.midX)
    let panY = start.panY + (midY - start.midY)

    // Back at fit, there is nothing to pan; snap rather than leave it adrift.
    if (next <= 1) { panX = 0; panY = 0 }
    setPan({ x: panX, y: panY })
  }

  const onPointerDown = (e) => {
    pointers.current.set(e.pointerId, { x: e.clientX, y: e.clientY })

    if (pointers.current.size >= 2) {
      beginPinch()
      // A two-finger gesture is never a page and never a pan.
      swipe.cancel()
      panning.current = false
      return
    }

    swipe.swipeProps.onPointerDown(e)

    if (zoom > 1) {
      panning.current = true
      last.current = { x: e.clientX - pan.x, y: e.clientY - pan.y }
      capture(e.currentTarget, e.pointerId, true)
    }
  }

  const onPointerMove = (e) => {
    const tracked = pointers.current.get(e.pointerId)
    if (tracked) {
      tracked.x = e.clientX
      tracked.y = e.clientY
    }

    // Pinch owns the gesture outright while two fingers are down, including
    // the motion of the finger that arrived first.
    if (pinch.current) {
      updatePinch()
      return
    }
    if (!tracked) return

    swipe.swipeProps.onPointerMove(e)

    if (panning.current) {
      setPan({ x: e.clientX - last.current.x, y: e.clientY - last.current.y })
    }
  }

  const endPointer = (e, cancelled) => {
    pointers.current.delete(e.pointerId)
    if (pointers.current.size < 2) pinch.current = null

    if (cancelled) swipe.swipeProps.onPointerCancel(e)
    else swipe.swipeProps.onPointerUp(e)

    capture(e.currentTarget, e.pointerId, false)
    panning.current = false
  }

  // Both pictures translate by exactly one stage width over the same interval,
  // so they stay edge to edge: the old one leaves in the gesture's direction
  // while the new one follows in from the opposite side.
  const slideStyles = slide && {
    incoming: {
      transform: slide.phase === 'start'
        ? `translate3d(${slide.dir === 1 ? slide.width + slide.startX : -slide.width + slide.startX}px, 0, 0)`
        : 'translate3d(0, 0, 0)',
      transition: slide.phase === 'start' ? 'none' : SLIDE_TRANSITION,
    },
    outgoing: {
      transform: slide.phase === 'start'
        ? `translate3d(${slide.startX}px, 0, 0) scale(${slide.scale})`
        : `translate3d(${slide.dir === 1 ? -slide.width : slide.width}px, 0, 0) scale(${slide.scale})`,
      transition: slide.phase === 'start' ? 'none' : SLIDE_TRANSITION,
    },
  }

  if (failed) {
    return <div className="preview-fallback">This image could not be decoded by the browser.</div>
  }

  const showPlaceholder = Boolean(placeholderSrc) && !placeholderFailed && !placeholderHidden
  const imageTransform = slideStyles
    ? slideStyles.incoming.transform
    : `translate3d(${pan.x + swipe.dx}px, ${pan.y}px, 0) scale(${zoom})`
  const imageTransition = slideStyles
    ? slideStyles.incoming.transition
    : swipe.active ? 'none' : undefined

  return (
    <div
      ref={stageRef}
      className={`preview-image-stage ${swipe.active ? 'is-swiping' : ''} ${slide ? 'is-sliding' : ''} ${zoom > 1 ? 'is-zoomed' : ''}`}
      onWheel={onWheel}
      onDoubleClick={reset}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={(e) => endPointer(e, false)}
      onPointerCancel={(e) => endPointer(e, true)}
      onClickCapture={swipe.swipeProps.onClickCapture}
    >
      {/* The old picture only exists while a page is sliding, so the gesture
          finishes with a real carousel instead of a swap in place. */}
      {slide && (
        <img
          className="preview-image preview-image-ghost"
          src={slide.from}
          alt=""
          aria-hidden="true"
          draggable={false}
          style={slideStyles.outgoing}
        />
      )}
      {/* Painted behind the placeholder so a cached thumbnail covers the text
          immediately instead of letting "Loading…" flash for one frame. */}
      {!loaded && !slide && !(showPlaceholder && placeholderLoaded) && (
        <div className="preview-loading">Loading…</div>
      )}
      {showPlaceholder && (
        <img
          className="preview-image preview-image-placeholder"
          src={placeholderSrc}
          alt=""
          aria-hidden="true"
          draggable={false}
          style={{ transform: imageTransform, transition: imageTransition }}
          onLoad={() => setPlaceholderLoadedKey(assetKey)}
          onError={() => setPlaceholderFailedKey(assetKey)}
        />
      )}
      <img
        className={`preview-image preview-image-sharp${loaded ? ' is-loaded' : ''}`}
        src={src}
        alt={alt || ''}
        draggable={false}
        style={{
          transform: imageTransform,
          transition: imageTransition,
        }}
        onLoad={() => {
          setLoadedSrc(src)
          onImageLoaded?.()
        }}
        onError={() => setFailedSrc(src)}
      />
    </div>
  )
}