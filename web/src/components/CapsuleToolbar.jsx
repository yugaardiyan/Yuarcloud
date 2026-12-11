import React, { useState, useRef, useEffect } from 'react'
import { useNavigate, useLocation } from 'react-router-dom'
import {
  Search, X, Download, Copy, Scissors, Share2,
} from 'lucide-react'
import {
  MyCloudGlyph, NewFolderGlyph, AddUserGlyph, SaveConfigGlyph, ReloadGlyph, TrashGlyph,
} from './icons'
import { useAuth } from '../context/AuthContext'
import { useFiles } from '../context/FileContext'
import { fireAndForget } from '../utils/fireAndForget'
import { pickFilesWithHandles } from '../utils/filePicker'
import PromptModal from './PromptModal'
import ConfirmModal from './ConfirmModal'

/**
 * The entire primary navigation lives in one pill.
 *
 * Left to right: search (expands to fill the pill), drive, trash,
 * account, and a highlighted create button on the far right.
 */
export default function CapsuleToolbar() {
  const navigate = useNavigate()
  const location = useLocation()
  const { user, isAdmin, logout } = useAuth()
  const {
    view,
    searchQuery, setSearchQuery, showSearch, showDrive, showTrash,
    createFolder, uploadFiles, items, emptyTrash, loading,
    exitSelectMode, selected, rawItems,
    downloadItem, downloadSelectedAsZip, copyToClipboard, cutItems, removeItems,
  } = useFiles()

  const [searchOpen, setSearchOpen] = useState(false)
  const [menu, setMenu] = useState(null) // 'account' | 'create' | null
  const [promptNewFolder, setPromptNewFolder] = useState(false)
  const [emptyTrashOpen, setEmptyTrashOpen] = useState(false)
  const [confirmTrashMarked, setConfirmTrashMarked] = useState(false)

  const accountRef = useRef(null)
  const createRef = useRef(null)
  const searchInputRef = useRef(null)
  const fileInputRef = useRef(null)
  const folderInputRef = useRef(null)

  // to be standing in — so it is enabled everywhere, exactly like Trash. It only
  // reads as inactive somewhere because it genuinely is not the current view.


  const gotoDrive = (switchScope) => {
    switchScope()
  }

  // ---- search ------------------------------------------------------------

  const openSearch = () => {
    setMenu(null)
    setSearchOpen(true)
  }

  const closeSearch = () => {
    setSearchOpen(false)
    if (searchQuery.trim()) {
      setSearchQuery('')
      gotoDrive(showDrive)
    }
  }

  // Focus once the field is open. Calling focus() forces a style recalc, so
  // the visibility flip that comes with .is-open has already been applied —
  // no rAF or timer guesswork, which matters because rAF is throttled in
  // background tabs.
  useEffect(() => {
    if (searchOpen) searchInputRef.current?.focus()
  }, [searchOpen])

  const submitSearch = (e) => {
    e.preventDefault()
    if (!searchQuery.trim()) return
    gotoDrive(() => showSearch(searchQuery.trim()))
    searchInputRef.current?.blur()
  }

  // Escape closes search first, then any open menu.
  useEffect(() => {
    const onKey = (e) => {
      if (e.key !== 'Escape') return
      if (searchOpen) closeSearch()
      else setMenu(null)
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchOpen, searchQuery])

  // "/" focuses search from anywhere, as in most file managers.
  useEffect(() => {
    const onKey = (e) => {
      if (['INPUT', 'TEXTAREA'].includes(e.target.tagName)) return
      if (e.key === '/') {
        e.preventDefault()
        openSearch()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [])

  // ---- menus -------------------------------------------------------------

  useEffect(() => {
    const onDown = (e) => {
      if (!accountRef.current?.contains(e.target) && !createRef.current?.contains(e.target)) {
        setMenu(null)
      }
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [])

  const go = (fn) => {
    fn()
    setMenu(null)
  }

  // Settings is a surface of its own, not a folder. The drive context is left
  // untouched while it is open (there is no folder to list), so `view.scope`
  // stays 'drive' and the My Cloud tab kept claiming to be the current place.
  // The marker follows the route instead: while Settings is up it belongs to
  // the account button, which is what opened it.
  const onSettings = location.pathname === '/admin' || location.pathname.startsWith('/admin/')
  // Photos is a route of its own, like Settings: the drive context is left as
  // it was, so the current-view marker follows the route and not the scope.
  const onPhotos = location.pathname === '/photos' || location.pathname.startsWith('/photos/')
  const driveTabActive = view.scope === 'drive' && !onSettings && !onPhotos

  // Which Settings tab is up decides what the far-right slot does. The slot
  // keeps its position either way; only the glyph and the action change.
  const settingsTab = onSettings
    ? (['users', 'chunked', 'stats', 'shares', 'audit'].includes(location.pathname.split('/')[2])
      ? location.pathname.split('/')[2]
      : 'users')
    : null

  const fireSettingsAction = (action) => {
    window.dispatchEvent(new CustomEvent('yuarcloud:settings-action', { detail: { action } }))
  }

  // "Upload files" goes through the File System Access API where it exists, so
  // the chosen files can be remembered and resumed after a reload. Without it
  // (Firefox, Safari, an insecure origin) the plain input does the same job.
  const openFilePicker = async () => {
    const result = await pickFilesWithHandles()
    if (result.unsupported) {
      fileInputRef.current?.click()
      return
    }
    if (result.cancelled || !result.files?.length) return
    fireAndForget(uploadFiles(result.files))
  }

  const handlePickFiles = (e) => {
    const picked = Array.from(e.target.files || [])
    if (picked.length) fireAndForget(uploadFiles(picked))
    e.target.value = ''
    setMenu(null)
  }

  const handlePickFolder = (e) => {
    const picked = Array.from(e.target.files || [])
    if (picked.length) fireAndForget(uploadFiles(picked))
    e.target.value = ''
    setMenu(null)
  }

  // ---- marked-file actions ------------------------------------------------
  //
  // Once more than one file is marked the navigation slots become the batch
  // actions: Share, Move to trash, Cut, Copy and Download. A single marked
  // item needs none of this — its own ⋯ button already carries the per-item
  // actions — so the pill only switches for a batch. Each action takes over
  // the exact slot (and therefore the position) of Search, My Cloud, Trash,
  // Account and Create, so nothing shifts under the pointer; dropping back
  // to one item (or none) restores the original pill.
  const markedIds = Array.from(selected)
  const marking = markedIds.length > 1 && view.scope !== 'trash'

  useEffect(() => {
    if (marking) setMenu(null)
  }, [marking])

  const downloadMarked = () => {
    if (markedIds.length === 1) {
      const item = rawItems.find((f) => f.id === markedIds[0])
      if (item) downloadItem(item)
      return
    }
    downloadSelectedAsZip(markedIds)
  }

  const copyMarked = () => copyToClipboard(markedIds)
  const cutMarked = () => cutItems(markedIds)
  // The share dialog lives in ContextMenuProvider, beside every other file
  // dialog. The capsule only raises the request with the marked set.
  const shareMarked = () => {
    window.dispatchEvent(new CustomEvent('yuar:share', { detail: { ids: markedIds } }))
  }

  // ---- pill --------------------------------------------------------------

  return (
    <div className="capsule" data-open={searchOpen || undefined}>
      {/*
        Nav buttons. This is the part that scrolls sideways on narrow phones —
        the pill keeps its shape, and Account/Create stay pinned outside the
        scroller so their dropdown menus are never clipped.
      */}
      <div className={`capsule-row ${searchOpen ? 'capsule-collapsed' : ''}`}>
        {marking ? (
          <button
            className="capsule-btn capsule-btn-primary"
            onClick={shareMarked}
            title="Share"
            aria-label="Share"
          >
            <Share2 size={19} />
          </button>
        ) : (
          <button
            className="capsule-btn"
            onClick={openSearch}
            title="Search ( / )"
            aria-label="Search"
          >
            <Search size={19} />
          </button>
        )}

        {marking ? (
          <button
            className="capsule-btn capsule-btn-primary"
            onClick={() => setConfirmTrashMarked(true)}
            title="Move to trash"
            aria-label="Move to trash"
          >
            <TrashGlyph />
          </button>
        ) : (
          <button
            className="capsule-btn"
            data-active={driveTabActive || undefined}
            onClick={() => go(() => gotoDrive(showDrive))}
            title="My Cloud"
            aria-label="My Cloud"
            aria-pressed={driveTabActive}
          >
            <MyCloudGlyph />
          </button>
        )}

        {marking ? (
          <button
            className="capsule-btn capsule-btn-primary"
            onClick={cutMarked}
            title="Cut"
            aria-label="Cut"
          >
            <Scissors size={19} />
          </button>
        ) : (
          <button
            className="capsule-btn"
            data-active={view.scope === 'trash' || undefined}
            onClick={() => go(() => gotoDrive(showTrash))}
            title="Trash"
            aria-label="Trash"
            aria-pressed={view.scope === 'trash'}
          >
            <TrashGlyph />
          </button>
        )}
      </div>

      {/* Account — in select mode the same slot becomes Copy. */}
      <div className={`capsule-dropdown ${searchOpen ? 'capsule-collapsed' : ''}`} ref={accountRef}>
        {marking ? (
          <button
            className="capsule-btn capsule-btn-primary"
            onClick={copyMarked}
            title="Copy"
            aria-label="Copy"
          >
            <Copy size={19} />
          </button>
        ) : (
          <>
          <button
            className="capsule-btn"
            onClick={() => {
              // Settings lives in its own chunk. Opening this menu is the
              // earliest point at which it may be wanted, and fetching it then
              // keeps the first click from showing the card vanish while the
              // chunk arrives.
              if (isAdmin) import('../pages/Admin')
              setMenu(menu === 'account' ? null : 'account')
            }}
            title={user?.display_name || user?.username}
            aria-label="Account"
            aria-expanded={menu === 'account'}
            aria-haspopup="true"
            data-active={(onSettings || onPhotos) || undefined}
            aria-current={(onSettings || onPhotos) ? 'page' : undefined}
          >
            <span className="capsule-avatar">
              {(user?.display_name || user?.username || 'U')[0].toUpperCase()}
            </span>
          </button>

          {menu === 'account' && (
            <div className="capsule-menu" role="menu">
              <div className="capsule-menu-head">
                <div className="capsule-menu-name">{user?.display_name || user?.username}</div>
              </div>

              {/* Photos is a view of its own, not a folder, so it sits here with
                  the account's other non-folder destinations instead of in the
                  folder nav. It used to be a capsule disc; the pill reads
                  calmer with one fewer, and the route marker follows it to the
                  account button like Settings does. */}
              <button
                className="capsule-menu-item"
                role="menuitem"
                data-current={onPhotos || undefined}
                aria-current={onPhotos ? 'page' : undefined}
                onClick={() => go(() => navigate('/photos'))}
              >
                Photos
              </button>

              {/* Settings is an admin-only surface. */}
              {isAdmin && (
                <button
                  className="capsule-menu-item"
                  role="menuitem"
                  onClick={() => go(() => navigate('/admin'))}
                >
                  Settings
                </button>
              )}

              <button
                className="capsule-menu-item danger"
                role="menuitem"
                onClick={() => { setMenu(null); logout() }}
              >
                Sign out
              </button>
            </div>
          )}
          </>
        )}
      </div>

        {/* Create / Empty trash — on the far right.
            In the regular scope this is a "+" menu with New folder +
            Upload actions. In the trash scope the create actions are
            hidden (you can't create inside the trash) and the button
            itself becomes a single "Empty trash" action.

            Search is a view, not a place you can put something: it has no
            folder id or path of its own, so createFolder/uploadFiles would
            fall back to My Cloud's root — a guess wearing a control's
            clothes. Trash set the precedent in this very slot: a view that
            is not a location does not offer to create inside itself.

            The button stays put either way and only goes inert when there
            is nothing to empty — hiding it made the right end of the pill
            jump sideways on every scope switch, and on an empty trash it
            left a bare gap where a control used to be.

            Emptying is permanent and there is no undo, so it asks first —
            same guard as every other destructive action in the app. */}
        {marking ? (
          // The far-right slot becomes Download for the marked batch. It keeps
          // the primary styling so the pill's shape and emphasis are unchanged.
          <button
            className="capsule-btn capsule-btn-primary"
            onClick={downloadMarked}
            title="Download"
            aria-label="Download"
          >
            <Download size={19} />
          </button>
        ) : onSettings ? (
          // The slot keeps its place on Settings; the action follows the tab
          // that is open. Users offers Add user, Chunked Upload offers the
          // save action for that form. The other tabs have nothing to create
          // or commit here, so the slot goes inert like it used to.
          settingsTab === 'users' ? (
            <button
              className="capsule-btn capsule-btn-primary"
              onClick={() => fireSettingsAction('add-user')}
              title="Add user"
              aria-label="Add user"
            >
              <AddUserGlyph />
            </button>
          ) : settingsTab === 'chunked' ? (
            <button
              className="capsule-btn capsule-btn-primary"
              onClick={() => fireSettingsAction('save-chunked-config')}
              title="Save configuration"
              aria-label="Save configuration"
            >
              <SaveConfigGlyph />
            </button>
          ) : settingsTab === 'audit' ? (
            <button
              className="capsule-btn capsule-btn-primary"
              onClick={() => fireSettingsAction('reload-audit')}
              title="Reload audit log"
              aria-label="Reload audit log"
            >
              <ReloadGlyph />
            </button>
          ) : (
            <button
              className="capsule-btn capsule-btn-primary"
              disabled
              title="No action in this tab"
              aria-label="No create action in this Settings tab"
            >
              <NewFolderGlyph />
            </button>
          )
        ) : view.scope === 'trash' ? (
          <button
            className="capsule-btn capsule-btn-danger"
            onClick={() => go(() => setEmptyTrashOpen(true))}
            disabled={loading || items.length === 0}
            title={items.length === 0 ? 'Trash is already empty' : 'Empty trash'}
            aria-label="Empty trash"
          >
            <TrashGlyph />
          </button>
        ) : view.scope !== 'drive' ? (
          // Search results are a view, not a location: there is no folder to
          // create inside, and createFolder/uploadFiles would fall back to the
          // storage root — silently filing the item in My Cloud from a screen
          // that was showing something else. The slot stays put and goes inert,
          // the same precedent the trash sets two branches up.
          <button
            className="capsule-btn capsule-btn-primary"
            disabled
            title="No create action in search results"
            aria-label="No create action in search results"
          >
            <NewFolderGlyph />
          </button>
        ) : (
          <div className={`capsule-dropdown ${searchOpen ? 'capsule-collapsed' : ''}`} ref={createRef}>
            <button
              className="capsule-btn capsule-btn-primary"
              onClick={() => setMenu(menu === 'create' ? null : 'create')}
              title="New folder / upload"
              aria-label="Create new"
              aria-expanded={menu === 'create'}
              aria-haspopup="true"
            >
              <NewFolderGlyph />
            </button>

            {menu === 'create' && (
              <div className="capsule-menu" role="menu">
                <button
                  className="capsule-menu-item"
                  role="menuitem"
                  onClick={() => { setMenu(null); setPromptNewFolder(true) }}
                >
                  New folder
                </button>
                <div className="capsule-menu-divider" />
                <button className="capsule-menu-item" role="menuitem" onClick={() => { setMenu(null); openFilePicker() }}>
                  Upload files
                </button>
                <button className="capsule-menu-item" role="menuitem" onClick={() => folderInputRef.current?.click()}>
                  Upload folder
                </button>
              </div>
            )}
          </div>
        )}

        {/* Search field — expands to fill the pill. */}
      <form className={`capsule-search ${searchOpen ? 'is-open' : ''}`} onSubmit={submitSearch}>
        {/*
          Close sits on the left, next to where the caret lands, so it can be
          hit without dragging the cursor across the field.
        */}
        <button
          type="button"
          className="capsule-search-clear"
          onClick={closeSearch}
          aria-label="Close search"
          tabIndex={searchOpen ? 0 : -1}
        >
          <X size={15} />
        </button>
        <input
          ref={searchInputRef}
          type="search"
          placeholder="Search files"
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
          aria-label="Search files"
          tabIndex={searchOpen ? 0 : -1}
        />
        <Search size={17} className="capsule-search-icon" />
      </form>

      <input ref={fileInputRef} type="file" multiple onChange={handlePickFiles} style={{ display: 'none' }} />
      <input
        ref={folderInputRef}
        type="file"
        webkitdirectory=""
        directory=""
        multiple
        onChange={handlePickFolder}
        style={{ display: 'none' }}
      />

      {/* Asked only from a view with no "here". The answer then flows into the
          prompt or the file pick, so nothing is ever filed somewhere the user
          did not choose and did not see. */}

      {promptNewFolder && (
        <PromptModal
          title="New folder"
          label="Folder name"
          placeholder="Folder name"
          confirmLabel="Create"
          onConfirm={createFolder}
          onCancel={() => setPromptNewFolder(false)}
        />
      )}

      {emptyTrashOpen && (
        <ConfirmModal
          simple
          title="Empty trash?"
          confirmLabel="Empty trash"
          danger
          onConfirm={() => { setEmptyTrashOpen(false); emptyTrash() }}
          onCancel={() => setEmptyTrashOpen(false)}
        />
      )}

      {confirmTrashMarked && (
        <ConfirmModal
          simple
          title={`Move ${markedIds.length > 1 ? 'items' : 'item'} to trash?`}
          confirmLabel="Move to trash"
          danger
          onConfirm={() => {
            fireAndForget(removeItems(markedIds))
            exitSelectMode()
            setConfirmTrashMarked(false)
          }}
          onCancel={() => setConfirmTrashMarked(false)}
        />
      )}
    </div>
  )
}
