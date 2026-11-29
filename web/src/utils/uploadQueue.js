/**
 * The unfinished-upload list and the file handles that go with it.
 *
 * Uploads run in the page, so a closed tab ends them. This module is what
 * survives: one small descriptor per file that had not finished when the page
 * went away. A FileSystemFileHandle is the only reference to a chosen file that
 * can be revived after a reload, but it cannot be JSON-encoded, so the handles
 * live in IndexedDB and the descriptors in localStorage, joined by a stable
 * identity.
 */

const QUEUE_KEY = 'yuarcloud:upload-queue'
const DB_NAME = 'yuarcloud-uploads'
const DB_VERSION = 1
const STORE = 'handles'

/** name + size + mtime: the same file across reloads, wherever it is going. */
export function fileIdentity(file) {
  return `${file.name}:${file.size}:${file.lastModified}`
}

// ------------------------------------------------------------------- queue

export function loadQueue() {
  try {
    const raw = localStorage.getItem(QUEUE_KEY)
    const list = raw ? JSON.parse(raw) : []
    return Array.isArray(list) ? list.filter((entry) => entry && entry.key) : []
  } catch {
    return []
  }
}

function saveQueue(list) {
  try {
    if (list.length) localStorage.setItem(QUEUE_KEY, JSON.stringify(list))
    else localStorage.removeItem(QUEUE_KEY)
  } catch {
    // Private mode or a full quota: losing the resume list is not worth
    // breaking an upload over.
  }
}

/** Add or replace entries, keyed so a retried file does not accumulate rows. */
export function addQueueEntries(entries) {
  const byKey = new Map(loadQueue().map((entry) => [entry.key, entry]))
  for (const entry of entries) byKey.set(entry.key, entry)
  saveQueue([...byKey.values()])
}

export function removeQueueEntries(keys) {
  const drop = new Set(keys)
  saveQueue(loadQueue().filter((entry) => !drop.has(entry.key)))
}

export function clearQueue() {
  saveQueue([])
}

// ----------------------------------------------------------------- handles

function openDatabase() {
  return new Promise((resolve, reject) => {
    if (typeof indexedDB === 'undefined') {
      reject(new Error('IndexedDB unavailable'))
      return
    }
    const request = indexedDB.open(DB_NAME, DB_VERSION)
    request.onupgradeneeded = () => {
      const db = request.result
      if (!db.objectStoreNames.contains(STORE)) db.createObjectStore(STORE)
    }
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  })
}

/** Run one request in a transaction and settle when the transaction does. */
async function transact(mode, work) {
  const db = await openDatabase()
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction(STORE, mode)
      const request = work(tx.objectStore(STORE))
      tx.oncomplete = () => resolve(request ? request.result : undefined)
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error)
    })
  } finally {
    db.close()
  }
}

export async function putHandle(identity, handle) {
  try {
    await transact('readwrite', (store) => store.put(handle, identity))
  } catch {
    // Only ever costs the user a re-pick later.
  }
}

export async function getHandle(identity) {
  try {
    return (await transact('readonly', (store) => store.get(identity))) || null
  } catch {
    return null
  }
}

export async function deleteHandle(identity) {
  try {
    await transact('readwrite', (store) => store.delete(identity))
  } catch {
    // Nothing to clean up.
  }
}
