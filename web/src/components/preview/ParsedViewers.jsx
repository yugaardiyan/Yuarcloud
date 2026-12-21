import { useState, useEffect } from 'react'
import { FileText, FileSpreadsheet, FileType, Archive } from 'lucide-react'
import { KIND, kindOf, parseLimitFor } from '../../utils/fileType'

import { sanitizeDocHtml } from './sanitizeDocHtml'
/**
 * Previewers for the formats the browser cannot play but can be handed the
 * bytes for: plain text, spreadsheets and Word documents.
 *
 * All three fetch the whole file with the Authorization header rather than
 * pointing a tag at the streaming URL, because each needs the complete body
 * before it can produce anything. That is why they all carry a size ceiling —
 * past it the answer is a download, not a frozen tab.
 */

function useParsedFile(url, limit) {
  const [state, setState] = useState({ status: 'loading', data: null, error: null, tooBig: false })

  useEffect(() => {
    let cancelled = false
    const controller = new AbortController()

    setState({ status: 'loading', data: null, error: null, tooBig: false })

    ;(async () => {
      try {
        const token = localStorage.getItem('access_token')
        const res = await fetch(url, {
          signal: controller.signal,
          headers: token ? { Authorization: `Bearer ${token}` } : {},
        })

        if (!res.ok) {
          // 413 is the server refusing an oversized inline read; anything
          // else is a real error worth surfacing.
          if (res.status === 413) {
            if (!cancelled) setState({ status: 'done', data: null, error: null, tooBig: true })
            return
          }
          throw new Error(`HTTP ${res.status}`)
        }

        const declared = Number(res.headers.get('Content-Length') || 0)
        if (declared && declared > limit) {
          if (!cancelled) setState({ status: 'done', data: null, error: null, tooBig: true })
          return
        }

        const buffer = await res.arrayBuffer()
        if (cancelled) return
        if (buffer.byteLength > limit) {
          setState({ status: 'done', data: null, error: null, tooBig: true })
          return
        }
        setState({ status: 'done', data: buffer, error: null, tooBig: false })
      } catch (err) {
        if (cancelled || err.name === 'AbortError') return
        setState({ status: 'done', data: null, error: err.message, tooBig: false })
      }
    })()

    return () => {
      cancelled = true
      controller.abort()
    }
  }, [url, limit])

  return state
}

/* ------------------------------------------------------------------ text -- */

const BINARY_PROBE = 8000

export function TextViewer({ url }) {
  const { status, data, error, tooBig } = useParsedFile(url, parseLimitFor(KIND.TEXT))
  const [wrap, setWrap] = useState(true)

  if (tooBig) return <TooBig />
  if (status === 'loading') return <div className="preview-loading">Loading…</div>
  if (error) return <div className="preview-fallback">Could not read this file ({error}).</div>

  // Decode leniently: a stray byte in a .log or .csv should not blank the view.
  let text
  try {
    text = new TextDecoder('utf-8', { fatal: false }).decode(data)
  } catch {
    return <div className="preview-fallback">This file is not valid UTF-8 text.</div>
  }

  // If the first slice is full of control bytes it is probably binary that
  // slipped past the extension check. Showing replacement characters would be
  // worse than saying so.
  const probe = text.slice(0, BINARY_PROBE)
  let control = 0
  for (const ch of probe) {
    const code = ch.codePointAt(0)
    if (code === 9 || code === 10 || code === 13) continue
    if (code < 32 || code === 127) control++
  }
  if (probe.length > 0 && control / probe.length > 0.1) {
    return <div className="preview-fallback">This file looks binary rather than text.</div>
  }

  const lines = text.split('\n').length
  return (
    <div className="preview-text">
      <div className="preview-text-bar">
        <span className="preview-text-meta">{lines.toLocaleString()} lines</span>
        <label className="preview-toggle">
          <input type="checkbox" checked={wrap} onChange={(e) => setWrap(e.target.checked)} />
          Wrap lines
        </label>
      </div>
      <pre className={wrap ? 'is-wrapped' : ''}>{text}</pre>
    </div>
  )
}

/* ----------------------------------------------------------------- sheet -- */

const SHEET_MAX_ROWS = 500
const SHEET_MAX_COLS = 80

export function SheetViewer({ url }) {
  const { status, data, error, tooBig } = useParsedFile(url, parseLimitFor(KIND.SHEET))
  const [active, setActive] = useState(0)
  const [parsed, setParsed] = useState(null)

  // Parse and convert off the main thread. xlsx is loaded only by this worker,
  // so users who never open a spreadsheet do not pay for it, and switching
  // sheet tabs reads the already-prepared rows instead of parsing again.
  useEffect(() => {
    if (status !== 'done') {
      setParsed(null)
      return
    }
    if (!data || data.byteLength === 0) {
      setParsed({ sheets: [], parseError: null })
      return
    }

    let cancelled = false
    setParsed(null)
    setActive(0)
    const worker = new Worker(new URL('../../workers/sheetWorker.js', import.meta.url), { type: 'module' })
    worker.onmessage = (event) => {
      if (cancelled) return
      const message = event.data || {}
      setParsed(
        message.error
          ? { sheets: null, parseError: message.error }
          : { sheets: message.sheets || [], parseError: null },
      )
    }
    worker.onerror = (event) => {
      if (cancelled) return
      worker.terminate()
      setParsed({
        sheets: null,
        parseError: event?.message || 'the spreadsheet reader could not start',
      })
    }
    worker.postMessage({
      buffer: data,
      maxRows: SHEET_MAX_ROWS,
      maxCols: SHEET_MAX_COLS,
    })

    return () => {
      cancelled = true
      worker.terminate()
    }
  }, [status, data])

  if (tooBig) return <TooBig />
  if (status === 'loading') return <div className="preview-loading">Loading…</div>
  if (error) return <div className="preview-fallback">Could not read this workbook ({error}).</div>
  if (parsed?.parseError) {
    return <div className="preview-fallback">This workbook could not be parsed ({parsed.parseError}).</div>
  }
  if (!parsed) return <div className="preview-loading">Preparing the spreadsheet reader…</div>

  const sheets = parsed.sheets || []
  if (sheets.length === 0) {
    return <div className="preview-fallback">This workbook has no sheets.</div>
  }

  const activeIndex = Math.min(active, sheets.length - 1)
  const sheet = sheets[activeIndex]
  const rows = sheet.rows
  const width = Math.min(rows.reduce((max, row) => Math.max(max, row.length), 0), SHEET_MAX_COLS)

  return (
    <div className="preview-sheet">
      {sheets.length > 1 && (
        <div className="preview-sheet-tabs">
          {sheets.map((s, i) => (
            <button
              key={s.name}
              className={`preview-sheet-tab ${i === activeIndex ? 'is-active' : ''}`}
              onClick={() => setActive(i)}
            >
              {s.name}
            </button>
          ))}
        </div>
      )}

      <div className="preview-sheet-scroll">
        <table>
          <tbody>
            {rows.map((row, ri) => (
              <tr key={ri} className={ri === 0 ? 'is-header' : ''}>
                {Array.from({ length: width }).map((_, ci) => {
                  const cell = row[ci]
                  const isFormula = cell && typeof cell === 'object' && 'f' in cell
                  const value = isFormula ? cell.w ?? '' : cell ?? ''
                  return (
                    <td key={ci} title={String(value) || undefined}>
                      {String(value)}
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <div className="preview-sheet-foot">
        Showing {Math.min(sheet.totalRows, SHEET_MAX_ROWS).toLocaleString()} of {sheet.totalRows.toLocaleString()} rows
        {width === SHEET_MAX_COLS && `, first ${SHEET_MAX_COLS} columns`}
        {sheet.totalRows > SHEET_MAX_ROWS && ' — download for the full sheet'}
      </div>
    </div>
  )
}

/* ------------------------------------------------------------------ docx -- */

export function DocViewer({ url }) {
  const { status, data, error, tooBig } = useParsedFile(url, parseLimitFor(KIND.DOC))
  const [html, setHtml] = useState(null)
  const [messages, setMessages] = useState([])
  const [parseError, setParseError] = useState(null)

  useEffect(() => {
    if (status !== 'done' || !data) return
    let cancelled = false

    import('mammoth/mammoth.browser')
      .then((mammoth) =>
        mammoth.convertToHtml({ arrayBuffer: data }, {
          // Word carries far more than "text": styling, headers, comments,
          // tracked changes. Asking for the semantic subset keeps the output
          // readable instead of emitting a wall of empty inline styles.
          styleMap: [
            "p[style-name='Title'] => h1:fresh",
            "p[style-name='Heading 1'] => h2:fresh",
            "p[style-name='Heading 2'] => h3:fresh",
            "p[style-name='Heading 3'] => h4:fresh",
            "p[style-name='Quote'] => blockquote:fresh",
          ],
        })
      )
      .then((result) => {
        if (cancelled) return
        setHtml(result.value)
        setMessages(result.messages || [])
      })
      .catch((err) => {
        if (!cancelled) setParseError(err.message)
      })

    return () => { cancelled = true }
  }, [status, data])

  if (tooBig) return <TooBig />
  if (status === 'loading') return <div className="preview-loading">Loading…</div>
  if (error) return <div className="preview-fallback">Could not read this document ({error}).</div>
  if (parseError) return <div className="preview-fallback">This document could not be parsed ({parseError}).</div>
  if (html === null) return <div className="preview-loading">Converting…</div>

  return (
    <div className="preview-doc">
      {/* Sanitised below, not by mammoth. Mammoth emits the hyperlink target
          from the document's relationship table verbatim and does no URL
          filtering at all, so a .docx can carry href="javascript:…" straight
          into the DOM. This is reachable from the *public* share page, where
          anyone holding a write link can plant the file and a visitor opens it
          — the injected script then runs on this origin and can read the
          session token out of localStorage. */}
      <div className="preview-doc-body" dangerouslySetInnerHTML={{ __html: sanitizeDocHtml(html) }} />
      {messages.length > 0 && (
        <div className="preview-doc-notes">
          {messages.length} formatting feature{messages.length === 1 ? '' : 's'} could not be
          represented in the browser. Download the file to see the original layout.
        </div>
      )}
    </div>
  )
}

/* --------------------------------------------------------------- fallback -- */

export function TooBig() {
  return (
    <div className="preview-fallback">
      <Archive size={28} />
      <p>This file is too large to render here. Download it to open it in a full app.</p>
    </div>
  )
}

/** Shown for anything the browser has no renderer for. */
export function UnsupportedPreview({ item }) {
  const icon =
    kindOf(item) === KIND.SHEET ? <FileSpreadsheet size={30} />
      : kindOf(item) === KIND.DOC ? <FileType size={30} />
        : kindOf(item) === KIND.TEXT ? <FileText size={30} />
          : <Archive size={30} />

  return (
    <div className="preview-fallback">
      {icon}
      <p>{unsupportedMessage(item)}</p>
    </div>
  )
}

function unsupportedMessage(item) {
  const ext = (item?.name || '').split('.').pop()?.toUpperCase()
  if (ext === 'XLS' || ext === 'DOC' || ext === 'PPT') {
    return `${ext} is the pre-2007 Office format and cannot be shown in a browser. Download it and open it in an office app — modern .${ext.toLowerCase()}x files open fine here.`
  }
  if (ext === 'ZIP' || ext === 'RAR' || ext === '7Z') {
    return 'Archives cannot be shown inline. Download the file to extract it.'
  }
  return 'No preview is available for this file type. Download it to open it.'
}