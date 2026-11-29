import { fileIdentity, putHandle } from './uploadQueue'

/**
 * Pick files through the File System Access API when the browser offers it.
 *
 * It is the only picker that returns a handle the page can keep, which is what
 * lets a large upload continue after a reload without the user finding the same
 * file again. Callers fall back to a hidden <input type="file"> when it is
 * missing.
 *
 * Resolves to:
 *   { files, handles }    a completed pick
 *   { cancelled: true }   the dialog was dismissed
 *   { unsupported: true } no API, or a refused call (insecure origin, no
 *                         transient activation) — use the input instead
 */
export async function pickFilesWithHandles() {
  if (typeof window.showOpenFilePicker !== 'function') return { unsupported: true }

  let handles
  try {
    handles = await window.showOpenFilePicker({ multiple: true })
  } catch (error) {
    return error?.name === 'AbortError' ? { cancelled: true } : { unsupported: true }
  }

  const files = []
  for (const handle of handles) {
    try {
      const file = await handle.getFile()
      files.push(file)
      await putHandle(fileIdentity(file), handle)
    } catch {
      // A handle that will not read must not drop the rest of the pick.
    }
  }
  return { files, handles }
}

/**
 * A plain multi-file picker, for browsers without the File System Access API
 * and for re-selecting files at resume time.
 *
 * The `cancel` event is what resolves a dismissed dialog; where it is missing
 * the promise stays pending, which the resume flow tolerates because its
 * entries are left untouched.
 */
export function pickFilesFallback() {
  return new Promise((resolve) => {
    const input = document.createElement('input')
    input.type = 'file'
    input.multiple = true
    input.style.display = 'none'
    let settled = false
    const finish = (files) => {
      if (settled) return
      settled = true
      input.remove()
      resolve(files)
    }
    input.addEventListener('change', () => finish(Array.from(input.files || [])))
    input.addEventListener('cancel', () => finish([]))
    document.body.appendChild(input)
    input.click()
  })
}
