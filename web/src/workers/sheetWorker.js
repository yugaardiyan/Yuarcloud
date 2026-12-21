import * as XLSX from 'xlsx'

self.onmessage = (event) => {
  const { buffer, maxRows, maxCols } = event.data || {}
  try {
    const workbook = XLSX.read(buffer, { type: 'array' })
    const sheets = workbook.SheetNames.map((name) => {
      const rows = XLSX.utils.sheet_to_json(workbook.Sheets[name], {
        header: 1,
        blankrows: false,
        defval: '',
      })
      return {
        name,
        totalRows: rows.length,
        rows: rows.slice(0, maxRows).map((row) => row.slice(0, maxCols)),
      }
    })
    self.postMessage({ sheets })
  } catch (err) {
    self.postMessage({ error: err?.message || String(err) })
  }
}
