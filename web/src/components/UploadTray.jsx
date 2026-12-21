import { X, ChevronDown, ChevronUp, CheckCircle, AlertCircle, XCircle, FolderUp, FileUp } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useUploads } from '../context/FileContext'
import { useWakeLock } from '../hooks/useWakeLock'
import { useUploadGuard } from '../hooks/useUploadGuard'
import { formatBytes } from '../utils/helpers'
import { formatRate, formatEta } from '../utils/uploadSpeed'

/** Floating panel showing in-flight uploads with per-file progress. */
export default function UploadTray() {
  const {
    uploads, clearUploads, cancelUpload,
    resumableUploads, resumeUploads, discardResumableUploads,
  } = useUploads()

  // Collapsing the panel keeps the batch running while giving the corner back.
  // A fresh batch always opens it again, so a new upload is never started hidden.
  const [minimized, setMinimized] = useState(false)
  const prevCountRef = useRef(0)
  const totalCount = uploads.length + resumableUploads.length
  useEffect(() => {
    if (prevCountRef.current === 0 && totalCount > 0) setMinimized(false)
    prevCountRef.current = totalCount
  }, [totalCount])

  // The tray and the toasts share the same bottom-right corner, so a toast
  // that fires while the tray is open would paint over it. Measuring the tray
  // and publishing its height as --upload-tray-h lets the toast container sit
  // above it instead of on top of it; when the tray unmounts the property is
  // removed and the toasts fall back to the card's bottom edge.
  // uploads.length is in the deps on purpose: the tray only renders once there
  // is something to show, so on the first upload the div does not exist when
  // the effect first runs. With [] the cleanup never re-ran and the variable
  // was never published, which left the toasts sitting on the tray.
  const trayRef = useRef(null)
  useEffect(() => {
    const el = trayRef.current
    if (!el) return
    const update = () => {
      document.documentElement.style.setProperty(
        '--upload-tray-h',
        `${el.offsetHeight + 8}px`
      )
    }
    update()
    const ro = new ResizeObserver(update)
    ro.observe(el)
    return () => {
      ro.disconnect()
      document.documentElement.style.removeProperty('--upload-tray-h')
    }
  }, [uploads.length, resumableUploads.length])

  // A phone that dims its screen suspends the tab and freezes the upload; hold
  // the screen on for as long as any row is still moving. Must run before the
  // empty-state return, because hooks cannot be called conditionally.
  const uploading = uploads.some((u) => u.status === 'uploading' || u.status === 'pending')
  useWakeLock(uploading)

  // Closing the tab mid-upload ends every request, so ask first. Same place as
  // the wake lock, and for the same reason: this must be unconditional.
  useUploadGuard(uploading)

  if (!uploads.length && !resumableUploads.length) return null

  const active = uploads.filter((u) => u.status === 'uploading' || u.status === 'pending')
  const hasFinishedRows = uploads.length > active.length
  const failed = uploads.filter((u) => u.status === 'error')
  const done = uploads.filter((u) => u.status === 'done')

  // The header names whatever the panel is currently doing. "Uploading" while
  // anything is moving, then what ended up happening once nothing is — a count
  // of failures matters more than a count of successes, because it is the one
  // that needs acting on.
  const heading = () => {
    if (active.length) return `Uploading (${active.length} in progress)`
    if (failed.length) {
      return done.length
        ? `Upload finished — ${failed.length} failed, ${done.length} uploaded`
        : `Upload finished — ${failed.length} failed`
    }
    if (done.length) {
      return done.length === 1 ? '1 file uploaded' : `${done.length} files uploaded`
    }
    return 'Uploads'
  }

  // What this row can honestly add to the percentage: a rate once there is
  // enough history to measure one, and a remaining time once there is a rate
  // to divide by. Either can be absent on its own.
  const inFlight = (job) => {
    const parts = []
    const rate = formatRate(job.bytesPerSec, formatBytes)
    if (rate) parts.push(rate)
    const eta = formatEta(job.etaSec)
    if (eta) parts.push(`${eta} left`)
    return parts
  }

  // A panel holding only the resume prompt has nothing worth folding away, so
  // the toggle appears once there are real rows.
  const canMinimize = uploads.length > 0
  const isMinimized = minimized && canMinimize

  return (
    <div className={`upload-tray${isMinimized ? ' is-minimized' : ''}`} ref={trayRef} role="region" aria-label="Uploads">
      <div className="upload-tray-header">
        <span className="upload-tray-title">{heading()}</span>
        <div className="upload-tray-actions">
          {/* Fold the panel to its title bar while a batch runs; the batch keeps
              going and the title still says how many are moving. */}
          {canMinimize && (
            <button
              type="button"
              className="icon-close"
              onClick={() => setMinimized((v) => !v)}
              aria-label={isMinimized ? 'Expand uploads' : 'Minimize uploads'}
              aria-expanded={!isMinimized}
              title={isMinimized ? 'Expand' : 'Minimize'}
            >
              {isMinimized ? <ChevronUp size={15} /> : <ChevronDown size={15} />}
            </button>
          )}
          {/* Only finished rows are dismissible here; active rows stay so they
              keep their cancel buttons. With nothing to clear, or only the
              resume prompt left, the X would look dead. */}
          {hasFinishedRows && (
            <button className="icon-close icon-close-danger" onClick={clearUploads} aria-label="Dismiss">
              <X size={15} />
            </button>
          )}
        </div>
      </div>

      {/* Shown only between batches: a previous visit ended with files still on
          the way. "Resume" re-acquires them — from a kept handle where possible,
          otherwise by asking — and continues from the server's offset. */}
      {resumableUploads.length > 0 && !uploading && (
        <div className="upload-resume">
          <div className="upload-resume-text">
            {resumableUploads.length === 1
              ? '1 upload did not finish'
              : `${resumableUploads.length} uploads did not finish`}
            <span className="upload-resume-hint">
              Resume to continue {resumableUploads.length === 1 ? 'it' : 'them'} where {resumableUploads.length === 1 ? 'it' : 'they'} stopped.
            </span>
          </div>
          <div className="upload-resume-actions">
            <button type="button" className="btn btn-primary btn-sm btn-pill" onClick={resumeUploads}>
              Resume
            </button>
            <button type="button" className="btn btn-ghost btn-sm btn-pill" onClick={discardResumableUploads}>
              Discard
            </button>
          </div>
        </div>
      )}

      <div className="upload-tray-body">
        {uploads.map((job) => (
          <div key={job.id} className={`upload-row${job.status === 'done' ? ' is-done' : ''}`}>
            <div className={`upload-row-icon ${job.status}`}>
              {job.status === 'done' && <CheckCircle size={15} />}
              {job.status === 'error' && <AlertCircle size={15} />}
              {job.status === 'cancelled' && <XCircle size={15} />}
              {/* The row already shows a progress bar and a percentage, so the
                  status icon stays static rather than spinning. */}
              {/* The glyph says what was picked — a folder or a file — not what
                  the row is doing. It used to swap from a folder to a file as
                  the upload moved from queued to running, which made a single
                  file look like it changed type. */}
              {(job.status === 'uploading' || job.status === 'pending') &&
                (job.isFolder ? <FolderUp size={15} /> : <FileUp size={15} />)}
            </div>

            <div className="upload-row-main">
              <div className="upload-row-top">
                <span className="upload-row-name truncate" title={job.name}>{job.name}</span>
                <span className="upload-row-size">{formatBytes(job.size)}</span>
              </div>
              {/* A finished row has nothing left to measure, so the bar goes
                  rather than sitting at a permanent 100%. The label below is
                  the receipt; a full bar next to it says nothing more. */}
              {job.status !== 'done' && (
                <div className="upload-bar">
                  <div className={`upload-bar-fill ${job.status}`} style={{ width: `${job.progress}%` }} />
                </div>
              )}
              <div className="upload-row-status">
                {job.status === 'pending' && 'Waiting…'}
                {job.status === 'uploading' && (
                  <>
                    {job.progress}%
                    {/* Speed and remaining time, each appearing only once it is
                        knowable. Early in a transfer there is not enough history
                        to say anything honest, and a confident "0 B/s" or a
                        wildly wrong ETA is worse than silence. */}
                    {inFlight(job).length > 0 && (
                      <span className="upload-row-detail"> · {inFlight(job).join(' · ')}</span>
                    )}
                  </>
                )}
                {job.status === 'done' && 'Upload completed'}
                {job.status === 'error' && (job.error || 'Failed')}
                {job.status === 'cancelled' && 'Cancelled'}
              </div>
            </div>

            {/* One X per row. The header's X dismisses the whole panel; this one
                stops just this file and leaves the rest of the batch running. */}
            {(job.status === 'uploading' || job.status === 'pending') && (
              <button
                type="button"
                className="upload-row-cancel"
                onClick={() => cancelUpload(job.id)}
                aria-label={`Cancel ${job.name}`}
                title="Cancel upload"
              >
                <X size={15} />
              </button>
            )}
          </div>
        ))}
      </div>
    </div>
  )
}

