import { useEffect } from 'react'

/**
 * Asks before the tab is closed while an upload is still moving.
 *
 * The uploader runs entirely in this page — there is no service worker — so
 * closing the tab ends every in-flight request. Files over the simple-upload
 * limit are resumable, but only if the user comes back and produces the file
 * again, so the cheapest fix is to stop the accidental close in the first
 * place.
 *
 * The wording is the browser's, not ours; a page may only arm the prompt.
 */
export function useUploadGuard(active) {
  useEffect(() => {
    if (!active) return

    const onBeforeUnload = (event) => {
      event.preventDefault()
      // Chrome needs returnValue set; the older engines that still read it
      // arm the dialog the same way.
      event.returnValue = ''
      return ''
    }

    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [active])
}
