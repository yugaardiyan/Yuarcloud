import { useEffect, useRef, useState } from 'react'

/**
 * True once the element has come near the viewport, and it stays true.
 *
 * Thumbnails use this to defer their per-file work — minting a preview token
 * and starting the download — until a row is actually looked at. A folder of
 * hundreds of photos would otherwise fire a token request and a fetch for every
 * one of them the moment the list rendered.
 */
export function useInView({ rootMargin = '320px' } = {}) {
  const ref = useRef(null)
  const [inView, setInView] = useState(false)

  useEffect(() => {
    if (inView) return undefined
    const el = ref.current
    if (!el) return undefined
    // No observer (old browser, test environment): show it rather than hide it.
    if (typeof IntersectionObserver === 'undefined') {
      setInView(true)
      return undefined
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setInView(true)
          observer.disconnect()
        }
      },
      { rootMargin },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [inView, rootMargin])

  return [ref, inView]
}
