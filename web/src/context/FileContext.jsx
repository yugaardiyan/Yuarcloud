import React, { createContext, useContext, useState, useCallback, useEffect, useLayoutEffect, useRef, useMemo } from 'react'
import { useNavigate, useLocation } from 'react-router-dom'
import { useAuth } from './AuthContext'
import { fileApi, apiError } from '../utils/api'
import { resolveConcurrentUploads, uploadFilesWithConcurrency } from '../utils/upload'
import { createSpeedTracker, etaFromRate } from '../utils/uploadSpeed'
import {
  loadQueue, addQueueEntries, removeQueueEntries, clearQueue,
  fileIdentity, getHandle, deleteHandle,
} from '../utils/uploadQueue'
import { pickFilesFallback } from '../utils/filePicker'
import toast from 'react-hot-toast'

const FileContext = createContext(null)

// Upload state lives in its own context because it is the one thing that
// changes many times a second: every progress event rewrites `uploads`. Folded
// into the file context, each tick handed a new value object to every
// useFiles() consumer and re-rendered the whole drive during an upload. Kept
// apart, only the tray subscribes to it.
const UploadContext = createContext(null)

/**
 * Look up an existing folder by its path, relative to the upload destination.
 *
 * Needed when creating a folder from a picked tree returns 409 — the directory
 * is already there, which is a success for our purposes, but the files inside
 * still need its id. Without this the subtree flattens into the destination,
 * which is the exact failure the tree walk exists to prevent.
 */
async function findFolderByPath(relPath, baseParentPath, cache) {
  try {
    // Re-uploading a folder tree hits 409 once per existing directory. Fetching
    // the flat list for every one of those turned a resume of 50 folders into
    // 50 full folder-list requests; share one fetch for the whole batch.
    if (!cache.foldersPromise) {
      cache.foldersPromise = fileApi
        .folderFlat()
        .then((response) => response.data?.folders || [])
    }
    const folders = await cache.foldersPromise
    const wanted = baseParentPath ? `${baseParentPath}/${relPath}` : relPath
    return folders.find((f) => f.path === wanted) || null
  } catch {
    cache.foldersPromise = null
    return null
  }
}

/**
 * Re-acquire a file from a handle kept across the reload.
 *
 * Permission may have lapsed since the handle was stored, so it is asked for
 * again — the resume starts from a click, which is what a permission request
 * needs. Returns null whenever the file cannot be produced unchanged.
 */
async function recoverFromHandle(entry) {
  const handle = await getHandle(entry.identity)
  if (!handle) return null

  try {
    if (typeof handle.queryPermission === 'function') {
      const options = { mode: 'read' }
      let permission = await handle.queryPermission(options)
      if (permission === 'prompt' && typeof handle.requestPermission === 'function') {
        permission = await handle.requestPermission(options)
      }
      if (permission !== 'granted') return null
    }
    const file = await handle.getFile()
    // name + size + mtime is the identity the handle was stored under; a file
    // replaced at the same path would otherwise resume the wrong bytes.
    return fileIdentity(file) === entry.identity ? file : null
  } catch {
    return null
  }
}

/**
 * A "view" is what the file browser is currently showing.
 *   - scope 'drive'   : the folder tree at currentPath
 *   - scope 'trash'   : flat list of trashed items
 *   - scope 'search'  : flat list of search hits
 *
 * "you are looking in the wrong place".
 */

/**
 * Read a view out of the URL. Every scope switch pushes a route, so the address
 * bar is the only place that decides what the browser shows — which is what
 * makes a reload land back where the user was. Before this the scope lived in
 * React state alone: a refresh on the trash sent you to the root.
 *
 * Returns null for routes the file browser does not own. The provider wraps the
 * whole app, so it is mounted on /admin and /login and /yc/:token too, and
 * anything that does not return null here gets read as a folder path — which is
 * how "directory not found" appeared on the settings page: /admin was parsed as
 * a folder called "admin" and requested from the file API.
 */
export function viewFromLocation(pathname, search) {
  const params = new URLSearchParams(search)

  if (pathname.startsWith('/trash')) return { scope: 'trash' }
  if (pathname.startsWith('/search')) {
    return { scope: 'search', query: params.get('q') || '' }
  }
  if (pathname !== '/cloud' && !pathname.startsWith('/cloud/')) return null

  // /cloud with no segment is the root, full stop. It must not fall back to
  // whatever folder was open before: that made "My Cloud" a no-op when the
  // previous view happened to be the same string, so clicking it issued no
  // request at all and left the old error on screen.
  const raw = pathname.replace(/^\/cloud\/?/, '')
  // decodeURIComponent per segment, not on the whole string: a folder may itself
  // contain a slash (%2F), and decoding the joined path would split it into two
  // levels that do not exist. An undecodable segment (a stray %) is left as-is
  // rather than throwing and blanking the browser.
  const path = raw
    .split('/')
    .map((seg) => {
      try {
        return decodeURIComponent(seg)
      } catch {
        return seg
      }
    })
    .join('/')

  return { scope: 'drive', path }
}

/** Build the route for a drive folder. */
export function driveHref(path) {
  if (!path) return '/cloud'
  // Encoded per segment, mirroring viewFromLocation. A literal '#' in a folder
  // name turned the rest of the path into a fragment and opened the wrong
  // folder; a '%' could make the route undecodable.
  return `/cloud/${path.split('/').map(encodeURIComponent).join('/')}`
}

/** Identifies a listing so a revisit can paint it before the server answers. */
function listingKey(v) {
  if (v.scope === 'search') return `search:${v.query || ''}`
  if (v.scope === 'trash') return 'trash'
  return `drive:${v.path || ''}`
}

// Enough history for normal navigation without keeping every folder ever opened
// in memory. The oldest key is dropped once the cap is reached.
const LISTING_CACHE_LIMIT = 50

export function FileProvider({ children }) {
  const navigate = useNavigate()
  const location = useLocation()

  const [items, setItems] = useState([])
  const [view, setView] = useState({ scope: 'drive', path: '', folderId: null })
  const [parentFolder, setParentFolder] = useState(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState(null)

  const [selected, setSelected] = useState(() => new Set())
  // When true, a plain tap/click toggles selection instead of activating the
  // item. Started from the context menu's "Select" entry so a phone user can
  // pick several files one at a time without holding anything down.
  const [selectMode, setSelectMode] = useState(false)
  const toggleSelectMode = useCallback(() => setSelectMode(prev => !prev), [])
  const exitSelectMode = useCallback(() => setSelectMode(false), [])
  const [clipboard, setClipboard] = useState({ action: null, ids: [] })
  const [sort, setSort] = useState({ key: 'name', direction: 'asc' })

  const [uploads, setUploads] = useState([])
  // Files whose upload had not finished when the page last went away, read
  // once at start-up. A resume, or a batch that finishes, rewrites this.
  const [resumableUploads, setResumableUploads] = useState(() => loadQueue())
  // One AbortController per in-flight upload, keyed by tray row id, so the X on
  // a row stops that file alone. Held in a ref because the controllers are not
  // render output; rebuilding them on every render would drop the handles the
  // cancel button needs.
  const uploadControllers = useRef(new Map())
  // A batch counter. Row ids already mix name/size/mtime/index, but two identical
  // picks started close together can produce the same string; the counter keeps
  // each batch's rows distinct so a cancel or a completion can never land on the
  // other batch's row.
  const uploadBatchSeq = useRef(0)
  const [searchQuery, setSearchQuery] = useState('')

  const requestId = useRef(0)

  // Listings already fetched in this session, keyed by view. Re-entering a
  // folder or switching back to a tab paints these in the same frame as the
  // route change, then revalidates in the background — so the browser never
  // shows the empty-folder state for a place it has already been.
  const listingCache = useRef(new Map())

  // ---------------------------------------------------------------- loading

  const load = useCallback(async (nextView, { silent = false } = {}) => {
    const target = nextView ?? view
    const id = ++requestId.current
    const key = listingKey(target)

    // No session means nothing to list. Skipping the request keeps the login
    // page quiet — otherwise every anonymous visit fired a 401 that surfaced
    // as "authorization header required".
    if (!localStorage.getItem('access_token')) {
      setItems([])
      setLoading(false)
      return
    }

    // A silent load revalidates behind rows the cache already painted; it must
    // not dim them or blank the pane while it runs.
    if (!silent) setLoading(true)
    setError(null)

    try {
      let response
      switch (target.scope) {
        case 'trash':
          response = await fileApi.listTrash()
          break
        case 'search':
          response = await fileApi.search(target.query || '', 200)
          break
        default: {
          const params = { path: target.path || '/' }
          if (target.folderId) params.parent_id = target.folderId
          response = await fileApi.list(params)
        }
      }

      // A newer request already landed; drop this stale response.
      if (id !== requestId.current) return

      const nextItems = response.data.files || []
      const nextParent = response.data.parent || null
      setItems(nextItems)
      setParentFolder(nextParent)

      let resolvedView = target
      if (target.scope === 'drive') {
        // Take the folder id from the listing response rather than from the
        // caller. Navigation is URL-driven, so the caller often only knows the
        // path; without this the view keeps folderId null and every upload
        // lands in My Cloud instead of the folder being browsed.
        resolvedView = {
          scope: 'drive',
          path: response.data.path || '',
          folderId: response.data.parent?.id ?? null,
        }
        setView(resolvedView)
      }
      setSelected(new Set())

      // Keep this listing for the next visit. Deleting before setting moves the
      // key to the end, so the entry evicted at the cap is the oldest one.
      const cache = listingCache.current
      cache.delete(key)
      cache.set(key, { items: nextItems, parent: nextParent, view: resolvedView })
      if (cache.size > LISTING_CACHE_LIMIT) cache.delete(cache.keys().next().value)
    } catch (err) {
      if (id !== requestId.current) return
      // An expired or absent session is not an error worth surfacing — the
      // axios interceptor clears it and the router sends you to /login.
      if (err.response?.status === 401) {
        setItems([])
        setError(null)
        return
      }
      const message = apiError(err, 'Failed to load files')
      // A background revalidation must not replace a listing that is already on
      // screen with an error page; report it and leave the cached rows alone.
      if (silent) {
        toast.error(message)
        return
      }
      setError(message)
      setItems([])
      toast.error(message)
    } finally {
      if (!silent && id === requestId.current) setLoading(false)
    }
  }, [view])

  // Just the listing.
  //
  // This also fetched /files/stats and stored it in state that nothing ever
  // rendered — the storage figure in the panel comes from /admin/stats, and
  // the drive has no status bar. So every upload, move, rename, restore and
  // trash paid for a second request whose result was discarded, and the state
  // it filled was the thing that looked frozen. Removed rather than refreshed:
  // there is nothing to refresh into.
  const { refreshUser } = useAuth()

  const refresh = useCallback(async () => {
    await load()
  }, [load])

  // Re-reads the account alongside the listing.
  //
  // The status bar's "N used" comes from user.used_bytes, which AuthContext reads
  // once at login. The server keeps that counter correct -- uploads, folder
  // copies, the share upload and every trash operation all adjust it -- but the
  // copy sitting in the client was written at sign-in and nothing touched it
  // again. So uploading four megabytes left the bar reading "12 B used" until
  // the page was reloaded, which made the figure look like a bug in the quota
  // check when it was only a stale field.
  //
  // Both requests go together rather than one after the other: they are
  // independent, and the bar and the listing should settle in the same tick so
  // the two halves of the status line never disagree mid-update.
  const reloadUsage = useCallback(async () => {
    // Every caller of this is a mutation that changed what a listing should
    // contain. Drop the cached copies so the next visit re-reads them instead
    // of painting rows that no longer exist; the current view is refetched by
    // the `load` below and cached again.
    listingCache.current.clear()
    await Promise.all([load(), refreshUser()])
  }, [load, refreshUser])

  // A finished upload must refresh whatever folder is on screen *now*, not the
  // one it started in. uploadFiles outlives the render that launched it, so the
  // reloadUsage it closed over still points at the old view; calling it snapped
  // the listing back to the source folder while the address bar stayed on the
  // new one. The ref always holds the newest callback.
  const reloadUsageRef = useRef(reloadUsage)
  useEffect(() => {
    reloadUsageRef.current = reloadUsage
  }, [reloadUsage])

  // The URL is the source of truth. Every scope switch and folder change navigates,
  // and this effect turns whatever route is on screen into the load it calls for.
  // That is what makes a refresh land back where the user was — the trash, the
  //
  // Re-entry has to reload, not just a changed URL. Leaving the drive's own
  // routes (/admin, /login) puts the view out of step with the address bar, and
  // coming back to /cloud then sees the URL it already knew — skipping that is
  // how the browser sat on the previous folder's error without asking for
  // anything. Keying the skip on the URL rather than on the view's contents also
  // keeps an empty folder from looping: loading calls setView, the view is a
  // dependency, so a guard keyed on what the view holds would re-fire forever on
  // a folder that stays empty.
  const loadedRouteRef = useRef(null)
  const onDriveRouteRef = useRef(false)

  // Holds the recent-bytes history behind each upload's speed figure. A ref
  // because it is written on every progress event and only ever read while
  // rendering the derived rate.
  const speedTrackerRef = useRef(null)
  if (speedTrackerRef.current === null) speedTrackerRef.current = createSpeedTracker()

  useLayoutEffect(() => {
    const target = viewFromLocation(location.pathname, location.search)

    // Not a file-browser route. Leave the view alone and mark that we are off
    // the drive, so the next entry reloads whatever it lands on.
    if (!target) {
      onDriveRouteRef.current = false
      return
    }

    const route = location.pathname + location.search
    if (onDriveRouteRef.current && loadedRouteRef.current === route) return
    onDriveRouteRef.current = true
    loadedRouteRef.current = route

    // Paint a listing the browser has already fetched in this same frame, then
    // let `load` revalidate it quietly. Without this the pane kept the previous
    // view's rows — or, when that view was empty, its "folder is empty" state —
    // until the round trip finished, which is the flash this effect exists to
    // remove. A layout effect (not a passive one) keeps the cached rows in the
    // same paint as the route change, so nothing old is drawn first.
    const cached = listingCache.current.get(listingKey(target))
    const enter = (v) => {
      if (cached) {
        setView(cached.view)
        setItems(cached.items)
        setParentFolder(cached.parent)
        setSelected(new Set())
        setLoading(false)
        setError(null)
        load(v, { silent: true })
        return
      }
      setView(v)
      load(v)
    }

    if (target.scope === 'trash') {
      enter({ scope: 'trash' })
      return
    }

    if (target.scope === 'search') {
      // An empty query has nothing to ask for; fall back to the root rather than
      // firing a search that would match everything.
      if (!target.query) {
        navigate('/cloud', { replace: true })
        return
      }
      setSearchQuery(target.query)
      enter({ scope: 'search', query: target.query })
      return
    }

    // Drive. `folderId` is left alone on purpose: it is cached identity, and
    // re-resolving it on every path change would mean a lookup request per
    // keystroke of navigation for no gain — the path is already the key.
    const folderId = view.scope === 'drive' && view.path === target.path ? view.folderId : null
    enter({ scope: 'drive', path: target.path, folderId })
  }, [location.pathname, location.search, load, navigate, view.scope, view.path, view.folderId])

  // ---------------------------------------------------------------- navigation

  const openFolder = useCallback((file) => {
    if (!file?.is_dir) return
    // Navigate rather than set state: the route is what a reload will replay, so
    // writing the view without writing the route would put the two out of step.
    navigate(driveHref(file.path))
  }, [navigate])

  const goToPath = useCallback((path) => {
    navigate(driveHref(path))
  }, [navigate])

  const showTrash = useCallback(() => {
    navigate('/trash')
  }, [navigate])

  const showSearch = useCallback((query) => {
    navigate(`/search?q=${encodeURIComponent(query)}`)
  }, [navigate])

  const showDrive = useCallback(() => {
    navigate('/cloud')
  }, [navigate])

  // ---------------------------------------------------------------- selection

  // Shift-range extends from an anchor, and the anchor has to be remembered
  // rather than inferred. It used to be read back out of the Set as
  // `prev.values().next().value`, which is the *first inserted* id, not the
  // last clicked one: click a, Ctrl-click c, Shift-click e and the range ran
  // from a to e — silently including b, which was never touched. Set insertion
  // order and click order agree exactly once, on the first click.
  const anchorRef = useRef(null)

  const select = useCallback((id, { additive = false, range = false } = {}) => {
    // Shift does not move the anchor, which is what makes repeated shift-clicks
    // extend the same window instead of walking it one row per click.
    if (!range) anchorRef.current = id

    setSelected((prev) => {
      const next = new Set(prev)
      if (range && prev.size > 0) {
        const from = items.findIndex((f) => f.id === (anchorRef.current ?? id))
        const target = items.findIndex((f) => f.id === id)
        if (from !== -1 && target !== -1) {
          const [lo, hi] = from < target ? [from, target] : [target, from]
          items.slice(lo, hi + 1).forEach((f) => next.add(f.id))
          return next
        }
      }
      if (additive) {
        if (next.has(id)) next.delete(id)
        else next.add(id)
      } else {
        next.clear()
        next.add(id)
      }
      return next
    })
  }, [items])

  const selectAll = useCallback(() => setSelected(new Set(items.map((f) => f.id))), [items])
  const clearSelection = useCallback(() => {
    // Clearing drops the anchor too. Left in place, a shift-click after an
    // Escape would range-select from something that is no longer selected.
    anchorRef.current = null
    setSelected(new Set())
  }, [])
  // Rubber-band selection commits a whole set at once. Calling select() per id
  // would re-render once per tile and, worse, run the anchor bookkeeping per
  // id — the anchor is the *last* item the pointer touched, not the last id in
  // DOM order that happened to be committed last.
  const selectMany = useCallback((ids, { additive = false } = {}) => {
    const list = Array.from(ids)
    if (!additive) anchorRef.current = list.length ? list[list.length - 1] : null
    setSelected((prev) => {
      const next = additive ? new Set(prev) : new Set()
      for (const id of list) next.add(id)
      return next
    })
  }, [])
  const isSelected = useCallback((id) => selected.has(id), [selected])
  const selectedItems = useMemo(() => items.filter((f) => selected.has(f.id)), [items, selected])

  // ---------------------------------------------------------------- sorting

  const toggleSort = useCallback((key) => {
    setSort((prev) => ({
      key,
      direction: prev.key === key && prev.direction === 'asc' ? 'desc' : 'asc',
    }))
  }, [])

  const sortedItems = useMemo(() => {
    const factor = sort.direction === 'asc' ? 1 : -1
    return [...items].sort((a, b) => {
      // Folders always lead, regardless of the sort direction.
      if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1
      let av = a[sort.key]
      let bv = b[sort.key]
      if (sort.key === 'name') {
        av = String(av).toLowerCase()
        bv = String(bv).toLowerCase()
      }
      if (av === bv) return a.name.localeCompare(b.name)
      return av > bv ? factor : -factor
    })
  }, [items, sort])

  // ---------------------------------------------------------------- mutations

  // `destination` is optional and exists for the views that are not locations.
  //
  // parent — the caller asks where first and passes the answer. Without it the
  // request silently landed in My Cloud, from a screen showing something else
  // entirely.
  const createFolder = useCallback(async (name, destination) => {
    const trimmed = (name || '').trim()
    if (!trimmed) return null

    // A folder can only be created inside the real drive tree, or where the
    // caller explicitly said to put it.
    //
    // The keys here are `id` and `path`, which is what the request below and
    // every other destination in this file reads. They were `parent_id` and
    // `parent_path`, so `where.id` and `where.path` were always undefined: the
    // folder was filed in My Cloud no matter which folder was on screen, and
    // the caller's own destination would have been dropped the same way.
    const where = destination || (view.scope === 'drive'
      ? { id: view.folderId, path: view.path }
      : { id: null, path: '' })

    try {
      const response = await fileApi.createFolder({
        name: trimmed,
        parent_id: where.id ?? null,
        parent_path: where.path ?? '',
      })
      // Refresh in place so the view stays on whatever the user was looking at.
      // Creating a folder can also change a cached listing it belongs to, so
      // those copies are dropped rather than left showing the old contents.
      listingCache.current.clear()
      await load()
      toast.success(`Folder "${trimmed}" created`)
      return response.data
    } catch (err) {
      toast.error(apiError(err, 'Failed to create folder'))
      throw err
    }
  }, [view, load])

  // A folder pick arrives as a flat FileList whose only record of structure is
  // webkitRelativePath. Uploading those files straight into the current folder
  // flattens the whole tree — every photo from photos/2024/summer/ landed side
  // by side in My Cloud, and folders full of identically-named files silently
  // overwrote each other's meaning on the way. The path is there; it was just
  // never read.
  const uploadFiles = useCallback(async (fileList, destination) => {
    const list = Array.from(fileList || [])
    if (!list.length) return
    const batch = ++uploadBatchSeq.current

    // Build the directory tree the pick implies, shallowest first so a child
    // never waits on a parent that does not exist yet. Each level's parents are
    // created by the iteration before it.
    //
    // A folder pick records the structure in webkitRelativePath. A resume has no
    // such path — a re-picked File is flat — so the remembered one travels on
    // the File under __relativePath and is read the same way.
    const relPathOf = (file) => file.webkitRelativePath || file.__relativePath || ''
    const dirOf = (file) => {
      const rel = relPathOf(file)
      const cut = rel.lastIndexOf('/')
      return cut < 0 ? '' : rel.slice(0, cut)
    }

    const dirPaths = [...new Set(list.map(dirOf).filter(Boolean))]
      .sort((a, b) => a.split('/').length - b.split('/').length || a.localeCompare(b))

    // A folder pick arrives through an <input webkitdirectory>, so every file
    // carries a webkitRelativePath; a plain file pick carries none. The tray
    // uses this to draw a folder or a file glyph, so "Upload folder" and
    // "Upload files" are told apart at a glance instead of both looking like
    // whatever status the row happens to be in.
    const fromFolder = list.some((file) => relPathOf(file))

    // `destination` overrides the current folder, for the views that are not
    // hands the answer over. Silently falling back to the root would file the
    // upload somewhere the user never chose and never saw.
    const baseParentId = destination
      ? destination.id ?? null
      : view.scope === 'drive' ? view.folderId : null
    const baseParentPath = destination
      ? destination.path || ''
      : view.scope === 'drive' ? view.path || '' : ''

    // dirId: absolute path (relative to the destination) -> created folder id
    const dirId = new Map([['', baseParentId]])
    const folderLookup = { foldersPromise: null }
    // A directory whose creation failed, and whose contents therefore have no
    // honest destination. They are skipped instead of falling back to the
    // parent, which is what used to flatten the tree.
    const failedDirs = new Set()

    for (const dirPath of dirPaths) {
      const parentPath = dirPath.includes('/') ? dirPath.slice(0, dirPath.lastIndexOf('/')) : ''
      const name = dirPath.slice(dirPath.lastIndexOf('/') + 1)
      try {
        const response = await fileApi.createFolder({
          name,
          parent_id: dirId.get(parentPath) ?? null,
          parent_path: parentPath ? `${baseParentPath}/${parentPath}` : baseParentPath,
        })
        dirId.set(dirPath, response.data?.id ?? null)
      } catch (err) {
        // A 409 here means the folder is already there, which is a success for
        // our purposes — but we need its id to file the contents into it.
        const existing = await findFolderByPath(dirPath, baseParentPath, folderLookup)
        if (!existing) {
          toast.error(apiError(err, `Could not create folder "${dirPath}"`))
          // Anything inside this directory would land in the wrong place.
          // Stop the tree here rather than flattening it by accident.
          failedDirs.add(dirPath)
          continue
        }
        dirId.set(dirPath, existing.id)
      }
    }

    // Skip every file whose directory (or one of its ancestors) could not be
    // created. `?? baseParentId` in parentIdFor would otherwise read the
    // failure as "put it at the top" and flatten the pick.
    const underFailedDir = (dir) => {
      let cur = dir
      while (cur) {
        if (failedDirs.has(cur)) return true
        const cut = cur.lastIndexOf('/')
        cur = cut < 0 ? '' : cur.slice(0, cut)
      }
      return false
    }
    const uploadable = list.filter((file) => !underFailedDir(dirOf(file)))
    if (!uploadable.length) return { results: [], failures: [] }

    // Fetch the admin's concurrency setting while the tray rows are being
    // built. It shares the uploader's cached limits with the chunk-size probe,
    // so this does not add a second round trip.
    const concurrencyPromise = resolveConcurrentUploads()

    const jobs = uploadable.map((file, i) => {
      const relPath = relPathOf(file)
      // The folder this file actually lands in, which is what the uploader's own
      // resume key is built from — so the queue entry and the tus fingerprint
      // refer to the same file in the same place.
      const destId = dirId.get(dirOf(file)) ?? baseParentId
      return {
        // Not crypto.randomUUID(): that is [SecureContext], so it is undefined on
        // plain HTTP over a LAN address — which is exactly how a self-hosted
        // server is usually reached. The throw happened before any tray row
        // existed and no caller passes a .catch, so the upload silently did
        // nothing at all. The index keeps same-named files distinct, which is the
        // job the id was actually doing.
        id: `${batch}:${file.name}:${file.size}:${file.lastModified}:${i}`,
        // What `loadQueue` keys this file's resume entry under.
        queueKey: `${file.name}:${file.size}:${file.lastModified}:${destId ?? ''}`,
        identity: fileIdentity(file),
        name: file.name,
        // Show where it is going. A folder pick with three report.doc in it is
        // otherwise three identical rows in the tray.
        label: relPath || file.name,
        // Folder pick vs file pick, for the tray's leading glyph.
        isFolder: fromFolder,
        size: file.size,
        lastModified: file.lastModified,
        relativePath: relPath,
        progress: 0,
        // Bytes actually sent, and what that works out to as a rate. Both are
        // absent rather than zero until there is enough evidence: a rate of 0
        // and "no rate yet" read very differently, and the first few hundred
        // milliseconds cannot tell them apart.
        loaded: 0,
        bytesPerSec: null,
        etaSec: null,
        status: 'pending',
        error: null,
      }
    })
    setUploads((prev) => [...prev, ...jobs])

    // Record the batch so a page that dies mid-upload can offer to continue.
    // Entries are dropped the moment a row reaches a terminal state, so only
    // unfinished work survives to the next visit.
    addQueueEntries(jobs.map((job) => ({
      key: job.queueKey,
      identity: job.identity,
      name: job.name,
      size: job.size,
      lastModified: job.lastModified,
      relativePath: job.relativePath,
      baseId: baseParentId,
      basePath: baseParentPath,
      isFolder: fromFolder,
      addedAt: Date.now(),
    })))
    // Hand each row its own controller before the pool starts, so a click on a
    // queued row's X is honoured even if that file has not begun yet.
    jobs.forEach((job) => uploadControllers.current.set(job.id, new AbortController()))

    // Job identity is the index, not the name. Two files with the same basename in
    // one pick — a folder upload of a/report.doc and b/report.doc, or two
    // picks while the first is still running — matched on name, so one success
    // marked both rows done: a failed upload was shown as Complete, and the
    // cleanup timer then removed the error row along with it.
    const jobIdAt = (index) => `${batch}:${uploadable[index]?.name}:${uploadable[index]?.size}:${uploadable[index]?.lastModified}:${index}`

    // Sample buffers for the rate, kept in a ref because they are written on
    // every progress event and never rendered directly.
    const speed = speedTrackerRef.current
    jobs.forEach((job) => speed.reset(job.id))

    const concurrency = await concurrencyPromise
    const { results, failures } = await uploadFilesWithConcurrency(uploadable, {
      concurrency,
      parentIdFor: (file) => dirId.get(dirOf(file)) ?? baseParentId,
      // Each row's own controller, so its X cancels that file and leaves the
      // rest of the batch running.
      signalFor: (index) => uploadControllers.current.get(jobIdAt(index))?.signal,
      onUpdate: ({ index, progress, loaded, confirmed, status, message }) => {
        const id = jobIdAt(index)
        const job = jobs.find((j) => j.id === id)
        // Done, failed or cancelled: whatever happens next, this row is no
        // longer something a reload should offer to resume.
        if (job && status !== 'uploading' && status !== 'pending') {
          removeQueueEntries([job.queueKey])
        }
        const bytesPerSec =
          status === 'uploading' && loaded != null ? speed.push(id, loaded, confirmed) : null
        // The remaining time is divided from the acknowledged offset, not the
        // optimistic one, for the same reason the rate is: bytes counted in the
        // socket buffer are not yet on the server, and an ETA built on them is
        // one the transfer cannot honour.
        const accounted = confirmed ?? loaded ?? job?.loaded ?? 0
        setUploads((prev) =>
          prev.map((j) =>
            j.id === id
              ? {
                  ...j,
                  // A cancel reports progress 0 from the pool, but the row had
                  // already drawn a bar; hold it where the user stopped instead
                  // of snapping back to empty.
                  progress: status === 'cancelled' ? j.progress : progress,
                  loaded: loaded ?? j.loaded,
                  // Cleared on completion rather than frozen: a finished upload
                  // reporting its final speed reads as still running.
                  bytesPerSec: status === 'uploading' ? bytesPerSec : null,
                  etaSec:
                    status === 'uploading' && bytesPerSec
                      ? etaFromRate(bytesPerSec, accounted, job?.size ?? 0)
                      : null,
                  status,
                  error: message || null,
                }
              : j
          )
        )
      },
    })

    setUploads((prev) =>
      prev.map((job) =>
        results.some((r) => jobIdAt(r.index) === job.id) ? { ...job, status: 'done', progress: 100 } : job
      )
    )

    if (results.length) {
      toast.success(`Uploaded ${results.length} file${results.length > 1 ? 's' : ''}`)
    }
    for (const failure of failures) {
      toast.error(apiError(failure.error, `Failed to upload ${failure.file.name}`))
    }

    await reloadUsageRef.current()

    // The pool has finished, so nothing in this batch can be cancelled any more;
    // drop its controllers rather than keeping them alive with the tray rows.
    // The rate history leaves on the same trip: it is only read while a row is
    // 'uploading', and a finished or failed row shows no speed, so keeping it
    // left the tracker holding one dead buffer per file ever uploaded.
    jobs.forEach((job) => {
      uploadControllers.current.delete(job.id)
      speed.forget(job.id)
    })

    // Rows that reached a terminal state cleared their queue entry above;
    // re-read so the resume banner reflects the batch without a reload.
    setResumableUploads(loadQueue())

    // Finished rows stay. They used to be swept away four seconds later, which
    // meant the tray emptied itself exactly when someone uploading a folder of
    // forty files was trying to check they had all arrived — the last few
    // landed with nobody left to see them land. Drive keeps them: the panel is
    // the receipt, and the dismiss button is how it is closed.
    return { results, failures }
  }, [view])

  // Keep in-progress rows: dismissing them hid live transfers whose only
  // cancel button lived in the tray. Only terminal receipts are cleared.
  const clearUploads = useCallback(
    () => setUploads((prev) => prev.filter((u) => u.status === 'uploading' || u.status === 'pending')),
    [],
  )

  /**
   * Continue the uploads a previous visit left unfinished.
   *
   * Anything a stored handle can still read comes back without a picker; the
   * rest the user re-selects. Files over the simple-upload limit then carry on
   * from the offset the server reports, so a transfer that was cut off resumes
   * near where it stopped rather than from zero.
   */
  const resumeUploads = useCallback(async () => {
    const entries = loadQueue()
    if (!entries.length) return

    const recovered = []
    const missing = []
    for (const entry of entries) {
      const file = await recoverFromHandle(entry)
      if (file) recovered.push({ entry, file })
      else missing.push(entry)
    }

    if (missing.length) {
      const picked = await pickFilesFallback()
      const byIdentity = new Map(picked.map((file) => [fileIdentity(file), file]))
      for (const entry of missing) {
        const file = byIdentity.get(entry.identity)
        if (file) recovered.push({ entry, file })
      }
    }

    if (!recovered.length) {
      // Nothing came back — the dialog was dismissed, or the files were not in
      // the pick. The entries stay for another try.
      setResumableUploads(loadQueue())
      return
    }

    // One upload per destination. uploadFiles rebuilds the folder tree from the
    // remembered relative path — creating a folder that already exists is a
    // no-op — and the files the handles supplied keep their place in it.
    const groups = new Map()
    for (const { entry, file } of recovered) {
      if (entry.relativePath) {
        try {
          Object.defineProperty(file, '__relativePath', {
            value: entry.relativePath,
            configurable: true,
          })
        } catch {
          // A locked-down File simply resumes at the base folder.
        }
      }
      const key = `${entry.baseId ?? ''}\u0000${entry.basePath ?? ''}`
      if (!groups.has(key)) {
        groups.set(key, { id: entry.baseId ?? null, path: entry.basePath || '', files: [] })
      }
      groups.get(key).files.push(file)
    }

    for (const group of groups.values()) {
      await uploadFiles(group.files, { id: group.id, path: group.path })
    }

    setResumableUploads(loadQueue())
  }, [uploadFiles])

  const discardResumableUploads = useCallback(async () => {
    const entries = loadQueue()
    clearQueue()
    setResumableUploads([])
    // A stored handle is only meaningful to the entry it was kept for.
    for (const entry of entries) {
      if (entry.identity) await deleteHandle(entry.identity)
    }
  }, [])

  /**
   * Stop one row's upload without touching the rest of the batch.
   *
   * Aborting the row's controller ends the in-flight request; the tus loop sees
   * the signal and reclaims its partial as well, so a cancelled large file does
   * not sit in temporary storage until the sweeper clears it. The row is marked
   * cancelled immediately rather than waiting for the abort to unwind, so the
   * click has a visible effect even when the request takes a moment to die.
   */
  const cancelUpload = useCallback((id) => {
    const controller = uploadControllers.current.get(id)
    if (controller) controller.abort()
    setUploads((prev) =>
      prev.map((job) =>
        job.id === id && (job.status === 'pending' || job.status === 'uploading')
          ? { ...job, status: 'cancelled', error: 'Cancelled', bytesPerSec: null, etaSec: null }
          : job
      )
    )
  }, [])

  const removeItems = useCallback(async (ids) => {
    const list = Array.from(ids || [])
    if (!list.length) return

    // Inside the trash the only sensible action is a permanent delete.
    const permanent = view.scope === 'trash'

    try {
      for (const id of list) {
        if (permanent) await fileApi.deletePermanent(id)
        else await fileApi.remove(id, false) // moves to trash
      }
      toast.success(
        permanent
          ? `Permanently deleted ${list.length} item${list.length > 1 ? 's' : ''}`
          : `Moved ${list.length} item${list.length > 1 ? 's' : ''} to trash`
      )
      setSelected(new Set())
    } catch (err) {
      toast.error(apiError(err, 'Failed to delete'))
      throw err
    } finally {
      // Reload whatever folder is on screen *now*, not the one this call
      // started in. Bound to the old view, deleting an item and then
      // navigating left the new folder showing the old one's contents — the
      // address bar moved and the list did not. It also has to run when a
      // batch fails part-way, or the items that did succeed stay on screen
      // until a manual refresh.
      await reloadUsageRef.current()
    }
  }, [view.scope])

  const restoreItems = useCallback(async (ids) => {
    const list = Array.from(ids || [])
    if (!list.length) return
    try {
      for (const id of list) await fileApi.restore(id)
      toast.success(`Restored ${list.length} item${list.length > 1 ? 's' : ''}`)
      setSelected(new Set())
    } catch (err) {
      toast.error(apiError(err, 'Failed to restore'))
      throw err
    } finally {
      await reloadUsageRef.current()
    }
  }, [])

  const emptyTrash = useCallback(async () => {
    try {
      const response = await fileApi.emptyTrash()
      toast.success(`Emptied trash (${response.data.removed} rows)`)
    } catch (err) {
      toast.error(apiError(err, 'Failed to empty trash'))
    } finally {
      await reloadUsageRef.current()
    }
  }, [])

  const renameItem = useCallback(async (id, name) => {
    const trimmed = (name || '').trim()
    if (!trimmed) return
    try {
      await fileApi.rename(id, trimmed)
      toast.success('Renamed')
    } catch (err) {
      toast.error(apiError(err, 'Failed to rename'))
      throw err
    } finally {
      await reloadUsageRef.current()
    }
  }, [])

  const moveItems = useCallback(async (ids, destination) => {
    const list = Array.from(ids || [])
    if (!list.length) return
    try {
      for (const id of list) await fileApi.move(id, destination)
      toast.success(`Moved ${list.length} item${list.length > 1 ? 's' : ''}`)
      setSelected(new Set())
    } catch (err) {
      toast.error(apiError(err, 'Failed to move'))
      throw err
    } finally {
      await reloadUsageRef.current()
    }
  }, [])

  const copyItems = useCallback(async (ids, destination) => {
    const list = Array.from(ids || [])
    if (!list.length) return
    try {
      for (const id of list) await fileApi.copy(id, destination)
      toast.success(`Copied ${list.length} item${list.length > 1 ? 's' : ''}`)
    } catch (err) {
      toast.error(apiError(err, 'Failed to copy'))
      throw err
    } finally {
      await reloadUsageRef.current()
    }
  }, [])


  // ---------------------------------------------------------------- clipboard

  const cutItems = useCallback((ids) => {
    setClipboard({ action: 'cut', ids: Array.from(ids) })
    toast.success(`Cut ${ids.size || ids.length} item(s)`)
  }, [])

  const copyToClipboard = useCallback((ids) => {
    setClipboard({ action: 'copy', ids: Array.from(ids) })
    toast.success(`Copied ${ids.size || ids.length} item(s)`)
  }, [])

  const clearClipboard = useCallback(() => setClipboard({ action: null, ids: [] }), [])

  const pasteInto = useCallback(async (targetFolderId = null, targetPath = '') => {
    if (!clipboard.action || !clipboard.ids.length) {
      toast('Clipboard is empty')
      return
    }
    const destination = { target_parent_id: targetFolderId, target_path: targetPath }
    if (clipboard.action === 'cut') {
      await moveItems(clipboard.ids, destination)
      clearClipboard()
    } else {
      await copyItems(clipboard.ids, destination)
    }
  }, [clipboard, moveItems, copyItems, clearClipboard])

  // ---------------------------------------------------------------- download

  const downloadItem = useCallback(async (item) => {
    // The browser fetches this one itself, from a URL carrying a short-lived
    // download token. That is what lets a large file stream straight to disk
    // with progress and resume; the old fetch-then-blob path had to buffer the
    // whole response and could not be retried mid-way.
    //
    // Minting the token goes through the shared axios instance, so an expired
    // access token is refreshed by the interceptor instead of failing the
    // download outright — the gap the old raw fetch left open.
    const filename = item.is_dir ? `${item.name}.zip` : item.name
    try {
      const { data } = await fileApi.downloadToken(item.id)
      const href = item.is_dir
        ? fileApi.downloadZipUrl(item.id, data.token)
        : fileApi.downloadUrl(item.id, data.token)
      triggerDownload(href, filename)
    } catch (error) {
      toast.error(apiError(error, `Failed to download ${filename}`))
    }
  }, [])

  // Download multiple selected files/folders as a single zip archive via the
  // batch endpoint. A single pick goes through downloadItem instead.
  const downloadSelectedAsZip = useCallback(async (idsOverride) => {
    const ids = idsOverride ? Array.from(idsOverride) : Array.from(selected)
    if (ids.length < 2) return
    try {
      const { data } = await fileApi.batchDownloadToken(ids)
      triggerDownload(fileApi.batchZipUrl(data.token), 'selection.zip')
      toast.success(`Downloading ${ids.length} items as zip`)
    } catch (error) {
      toast.error(apiError(error, 'Failed to download selection as zip'))
    }
  }, [selected])

  // The file context value is memoized so it keeps its identity while uploads
  // churn: without this, a progress tick still handed every useFiles() consumer
  // a new object even though none of these fields had changed.
  const value = useMemo(() => ({
    items: sortedItems,
    rawItems: items,
    view,
    parentFolder,
    loading,
    error,
    selected,
    selectedItems,
    selectMode,
    toggleSelectMode,
    exitSelectMode,
    select,
    selectMany,
    selectAll,
    clearSelection,
    isSelected,
    clipboard,
    cutItems,
    copyToClipboard,
    clearClipboard,
    pasteInto,
    sort,
    toggleSort,
    searchQuery,
    setSearchQuery,
    openFolder,
    goToPath,
    showTrash,
    showSearch,
    showDrive,
    refresh,
    createFolder,
    uploadFiles,
    removeItems,
    restoreItems,
    emptyTrash,
    renameItem,
    moveItems,
    copyItems,
    downloadItem,
    downloadSelectedAsZip,
  }), [
    sortedItems, items, view, parentFolder, loading, error, selected, selectedItems,
    selectMode, toggleSelectMode, exitSelectMode, select, selectMany, selectAll,
    clearSelection, isSelected, clipboard, cutItems, copyToClipboard, clearClipboard,
    pasteInto, sort, toggleSort, searchQuery, setSearchQuery, openFolder, goToPath,
    showTrash, showSearch, showDrive, refresh, createFolder, uploadFiles, removeItems,
    restoreItems, emptyTrash, renameItem, moveItems, copyItems, downloadItem,
    downloadSelectedAsZip,
  ])

  const uploadValue = useMemo(() => ({
    uploads,
    clearUploads,
    cancelUpload,
    resumableUploads,
    resumeUploads,
    discardResumableUploads,
  }), [
    uploads, clearUploads, cancelUpload,
    resumableUploads, resumeUploads, discardResumableUploads,
  ])

  return (
    <FileContext.Provider value={value}>
      <UploadContext.Provider value={uploadValue}>
        {children}
      </UploadContext.Provider>
    </FileContext.Provider>
  )
}

function triggerDownload(href, filename, revoke = false) {
  const link = document.createElement('a')
  link.href = href
  link.download = filename
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  if (revoke) setTimeout(() => URL.revokeObjectURL(href), 1000)
}

export function useFiles() {
  const ctx = useContext(FileContext)
  if (!ctx) throw new Error('useFiles must be used inside <FileProvider>')
  return ctx
}

export function useUploads() {
  const ctx = useContext(UploadContext)
  if (!ctx) throw new Error('useUploads must be used inside <FileProvider>')
  return ctx
}
