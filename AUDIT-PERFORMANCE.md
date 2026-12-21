# Audit Performa Yuarcloud

Tanggal: 5 Desember 2026
Cakupan: backend Go (`cmd/`, `internal/`) dan frontend React (`web/src/`).
Sifat: audit **baca-saja**; setiap temuan dibaca ulang langsung di sumber (bukan dari ringkasan otomatis); kutipan kode diambil apa adanya dari berkas. Audit ini sendiri tidak mengubah kode. Perbaikan yang dikerjakan setelahnya dicatat di bagian **Status perbaikan**.
Metode: pemetaan struktur → penelusuran tiap area (runtime HTTP, data layer, pipeline transfer/gambar, frontend) → verifikasi tiap temuan di `file:line`.

Catatan: level keparahan di sini berbasis pembacaan kode dan dampak yang wajar, bukan hasil benchmark, kecuali angka yang dikutip eksplisit berasal dari komentar kode (mis. WAL). Audit korektif/keamanan ada terpisah di `AUDIT.md`.

Baseline yang relevan: `go 1.23`, gin + gorm (SQLite/Postgres), frontend React+Vite. Bundle terpasang: `index` 323 KB (eager), `xlsx` 481 KB dan `mammoth` 292 KB (keduanya on-demand), CSS 65 KB.

---

## Ringkasan

| # | Temuan | Area | Tingkat |
|---|---|---|---|
| P1 | Thumbnail buffer seluruh sumber di luar batas konkurensi → memori tak terbatas | gambar | Tinggi |
| P2 | Thumbnail 64px mendekode gambar resolusi penuh | gambar | Tinggi |
| P3 | Tidak ada kompresi respons (gzip/brotli) | HTTP | Tinggi |
| P4 | `ListTrash` O(n²) | DB | Tinggi |
| P5 | ~~`read`/`write` timeout 30s memotong transfer besar~~ — **sudah ditangani** lewat `liftTransferDeadlines` di tiap handler transfer | HTTP | Bukan masalah |
| P6 | State upload di context global me-render ulang seluruh aplikasi | frontend | Tinggi |
| P7 | Cache pratinjau tidak pernah dibersihkan; satu berkas per lebar | gambar | Sedang |
| P8 | Operasi subtree = satu UPDATE/INSERT per baris | DB | Sedang |
| P9 | Pencarian pakai wildcard di depan (`%q%`) | DB | Sedang |
| P10 | `FolderTree` memuat seluruh folder scope tiap picker dibuka | DB | Sedang |
| P11 | Assembly selalu menghitung sha256 walau klien tidak mengirim checksum | transfer | Sedang |
| P12 | Listener `scroll` global menutup menu tiap event → re-render | frontend | Sedang |
| P13 | `FileList` merender semua baris tanpa virtualisasi | frontend | Sedang |
| P14 | Parsing xlsx/mammoth di main thread | frontend | Sedang |
| P15 | `ListFiles` = listing disk + query DB + adopsi tiap buka folder | DB/IO | Rendah–Sedang |
| P16 | `StorageStats` = 3 query agregat terpisah (ternyata tidak lagi dipanggil dari jalur upload) | DB | Bukan masalah |
| P17 | Pencocokan subtree/anak pakai wildcard di depan (`path LIKE 'x/%'`) → `SCAN` tanpa indeks | DB | Sedang |

### Status perbaikan

Putaran implementasi lanjutan sesudah audit ini mengerjakan temuan berikut (semua disertai tes dan lolos `go test` + `npm run build`):

- **P1 — diperbaiki.** `acquire()` dipindah sebelum `io.ReadAll` (`internal/imageproc/imageproc.go`), sehingga satu batas membatasi buffer + decode sekaligus.
- **P3 — diperbaiki.** Middleware gzip baru (`internal/middleware/gzip.go`, `gzip_test.go`), dipasang di `cmd/server/main.go`; hanya rute transfer mentah (`/preview`, `/download`, `/download-zip`, tus) dan aset biner yang di-skip, sedangkan JSON API (termasuk `/api/files/photos`, pencarian, dan children share) ikut dikompresi.
- **P4 — diperbaiki.** `ListTrash` jadi linear: indeks folder sampah sekali, lalu tiap baris menguji leluhurnya (`internal/handler/file_trash.go`), plus tes (`file_trash_test.go`).
- **P6 — diperbaiki.** State upload dipisah ke `UploadContext` dan nilai `FileContext` di-`useMemo` (`web/src/context/FileContext.jsx`); hanya `UploadTray` yang ikut tiap progress tick.
- **P7 — diperbaiki.** Lebar pratinjau di-snap ke tier tetap (`imageproc.ClosestWidth`, tes `imageproc_test.go`) dan cache disapu berkala-diri (`preview_thumb.go`).
- **P11 — diperbaiki.** sha256 assembly hanya dihitung bila klien mengirim checksum (`internal/storage/local_chunked.go`).
- **P12 — diperbaiki.** Listener `scroll`/`resize` global kini bail saat menu tak terlihat, dan nilai `ContextMenuContext` di-`useMemo` (`web/src/components/ContextMenuProvider.jsx`).
- **P8 — diperbaiki.** Operasi subtree tidak lagi menulis satu baris per perintah: rename dan move memakai satu `UPDATE` prefix-swap (`subtreePathExpr`/`rewriteDescendantPaths`), trash dan restore menulis seluruh subtree — termasuk akarnya — dalam satu `UPDATE`, dan copy memakai `CreateInBatches` dengan ID clone serta `parent_id` yang ditentukan sebelum insert sehingga tidak perlu update leluhur pasca-copy (`internal/handler/file_query.go`, `file_rename.go`, `file_trash.go`). Tes menambah kasus nama multi-byte dan subtree trash (`subtree_ops_test.go`).
- **P13 — diperbaiki.** Baris daftar memakai `content-visibility: auto` + `contain-intrinsic-size` (`web/src/styles/main.css` `.file-row`), sehingga folder berisi ribuan berkas hanya menata dan melukis baris di sekitar viewport. Tinggi baris seragam, jadi scrollbar tetap stabil.
- **P17 — diperbaiki.** Pencocokan subtree/anak tidak lagi memakai wildcard di depan. Semua `path LIKE 'x/%'` diganti rentang setengah-terbuka `[x+"/", x+"0")` — batas byte yang sama dengan `scope.ScopeRange` — sehingga query memakai indeks `path` alih-alih `SCAN` tabel, dan membandingkan huruf besar/kecil persis (LIKE melipat ASCII). Berlaku untuk listing folder (`file.go`), adopsi entri disk (`file_adopt.go`), browse share (`share_browse.go`), rename/move (`rewriteDescendantPaths`), trash/restore, quota, delete, dan empty-trash (`file_trash.go`, `file_quota.go`). Tes: `subtree_range_test.go`.
- **P9 — diperbaiki.** Pencarian substring tidak lagi memindai tabel. Indeks FTS5 tokenizer `trigram` (`internal/database/search_index.go`: tabel external-content `files_search` + tiga trigger sinkron) menjawab `name LIKE '%q%'` dari indeks; kueri < 3 karakter jatuh ke LIKE. Backfill sekali lewat marker; hanya SQLite (Postgres tetap LIKE). Build kini memakai tag `sqlite_fts5` (`Makefile`, `Dockerfile`); tanpa tag, indeks dilepas dan pencarian memakai LIKE dengan aman. Tes: `search_index_test.go`, `search_fts_test.go`.
- **P2 — dimitigasi.** Decode tetap resolusi penuh, tetapi dibatasi keras: `MaxSourcePixels` (64 MP) di samping `MaxSourceDimension` (12000 px), dan `maxConcurrentRenders` 4→2. Puncak decode ≈ 512 MB; frame 108 MP ditolak sebelum bitmap dialokasikan. Decoder ber-skala (libvips) tetap tidak dipakai. Tes: `TestTooLarge`, `TestRenderRejectsTooManyPixels`.
- **P14 — diperbaiki untuk spreadsheet.** Parsing dan konversi SheetJS dipindah ke Web Worker (`web/src/workers/sheetWorker.js`) dengan batas 500 baris × 80 kolom per lembar yang dikirim balik ke UI; `xlsx` kini hanya dimuat di chunk worker (`sheetWorker-*.js`). `mammoth` tetap di main thread karena bergantung pada `DOMParser`/`document`.

Sengaja **belum** diubah agar tetap bedah dan aman:

- **P2** — decoder ber-skala (dependensi baru) tetap tidak dipakai; risiko OOM dibatasi lewat batas piksel + concurrency (lihat catatan).
- **P15** — tetap rekomendasi; lihat catatan. **P14** selesai untuk SheetJS; `mammoth/mammoth.browser` memakai `DOMParser`/`document`, yang tidak tersedia di Web Worker.
- **P10, P16** — ternyata **tidak terpakai** lagi oleh frontend; bukan masalah (lihat catatan).
- **P5** — ternyata **sudah** ditangani di kode (`liftTransferDeadlines`); tidak ada perubahan (lihat di bawah).

---

## Tinggi

### P1. Pratinjau thumbnail menahan seluruh sumber sebelum masuk batas konkurensi
- Lokasi: `internal/imageproc/imageproc.go:144`, `internal/imageproc/imageproc.go:157`; batas di `internal/handler/preview_thumb.go:26,32`.
- Bukti:
```go
// imageproc.go
raw, err := io.ReadAll(src)        // :144  — buffer seluruh sumber
...
r.acquire()                        // :157  — SEMAFOR BARU DIAMBIL SETELAH INI
img, err := imaging.Decode(bytes.NewReader(raw), ...)
```
- Fakta: batas konkurensi decode = 4 (`maxConcurrentRenders`), tetapi `io.ReadAll` terjadi **sebelum** `acquire()`. Tiap request bisa menahan sampai `maxThumbSourceBytes` (80 MiB, `preview_thumb.go:26`) di memori tanpa batas jumlah request bersamaan.
- Dampak: folder berisi gambar besar yang dibuka bersamaan → N×80 MiB byte terkompresi + bitmap hasil decode (gambar 12000×12000 ≈ 576 MB RGBA). Hanya decode yang dibatasi 4; **memori buffering tidak dibatasi**. Bisa OOM.
- Perbaikan: panggil `acquire()` sebelum `io.ReadAll`; tambahkan batas total byte in-flight (bukan sekadar jumlah decode); turunkan `MaxSourceDimension`/`maxThumbSourceBytes`; idealnya decode dari stream bertahap alih-alih `ReadAll`.

### P2. Thumbnail kecil mendekode gambar resolusi penuh
- Lokasi: `internal/imageproc/imageproc.go:160`, `internal/imageproc/imageproc.go:169`.
- Bukti:
```go
img, err := imaging.Decode(bytes.NewReader(raw), imaging.AutoOrientation(true)) // :160 decode penuh
...
img = imaging.Fit(img, maxDim, maxDim, imaging.CatmullRom)                      // :169 baru dikecilkan
```
- Fakta: `?w=64` tetap mendekode seluruh resolusi lebih dulu, lalu mengecilkan. Ini tidak diubah — downsampling saat decode butuh dependensi native (libvips) yang tidak sepadan untuk image multi-arch.
- Dampak: CPU dan memori sebanding ukuran asli untuk output 64px; latensi pertama kali tinggi dan memperbesar risiko OOM.
- Perbaikan: **dibatasi keras (mitigasi).** `internal/imageproc/imageproc.go` kini memeriksa dua batas sebelum bitmap dialokasikan: `MaxSourceDimension` (12000 px per sisi) dan `MaxSourcePixels` (64 MP). Frame 12000×9000 (108 MP) yang lolos batas sisi kini ditolak. `maxConcurrentRenders` diturunkan 4→2, sehingga puncak memori decode dibatasi ≈ 2 × 64 MP × 4 B ≈ 512 MB, ditambah buffer sumber ≤ 80 MiB per render. Foto 50 MP (8192×6144) tetap dapat thumbnail; 108 MP tidak (jatuh ke original/ikon). Tes: `TestTooLarge`, `TestRenderRejectsTooManyPixels`.
- Status: **mitigasi selesai.** Decode resolusi penuh untuk gambar ≤ 64 MP masih ada; perbaikan sejati (decoder ber-skala / preview turunan) tetap butuh dependensi dan dicatat sebagai batas, bukan dikerjakan.

### P3. Tidak ada kompresi respons
- Lokasi: `cmd/server/main.go:187-189` (dan tidak ada middleware gzip di `go.mod`).
- Bukti:
```go
router := gin.New()
router.Use(gin.Recovery())
router.Use(gin.Logger())
```
- Fakta: hanya Recovery/Logger/CORS/rate-limit. Tidak ada gzip/brotli.
- Dampak: seluruh JSON API, shell HTML, dan JS/CSS dikirim tanpa kompresi. Teks biasanya menyusut 3–10×. Di uplink lambat ini penghematan bandwidth/latensi terbesar yang tersedia. (Aset ber-hash sudah `immutable`, jadi sebagian tertutup cache browser pada kunjungan ulang.)
- Perbaikan: tambahkan middleware gzip yang melewati tipe yang sudah terkompresi (`image/*`, `video/*`, `audio/*`, `application/zip`) agar unduhan tidak dikerjakan dua kali.

### P4. `ListTrash` kuadratik terhadap jumlah baris sampah
- Lokasi: `internal/handler/file_trash.go:76-93`.
- Bukti:
```go
for i := range files {
    item := &files[i]
    nested := false
    for j := range files {
        if j == i { continue }
        if strings.HasPrefix(item.Path, trashPrefixFor(files[j].ID)+"/") { nested = true; break }
    }
```
- Dampak: tiap item memindai seluruh himpunan sampah dan membangun `trashPrefixFor` baru setiap pasangan. Sampah ribuan entri (mis. hasil hapus folder besar) → jutaan perbandingan + alokasi, **setiap kali halaman Trash dibuka**.
- Perbaikan: hitung himpunan prefix folder-sampah sekali (`map[string]struct{}` atau slice terurut), lalu uji keberadaan O(1).

### P5. ~~Timeout baca/tulis 30 detik memotong transfer besar~~ — sudah ditangani
- Status: **terverifikasi sudah diperbaiki** pada penelusuran ulang.
- Lokasi: `internal/handler/deadlines.go` (`liftTransferDeadlines`/`applyTransferDeadlines`), dipanggil di 22 titik pada `file.go`, `file_folder_download.go`, `file_chunked.go`, `tus.go`, `preview.go`, dan `share.go`.
- Fakta: default `read_timeout`/`write_timeout` 30s hanya berlaku untuk rute API biasa. Setiap handler yang memindahkan berkas memanggil `liftTransferDeadlines`, yang menghapus deadline tulis dan mengganti deadline baca seluruh-request dengan deadline *idle* (60s) yang diperbarui tiap read — jadi transfer lambat tetap hidup, tetapi koneksi yang benar-benar diam tetap gagal dengan cepat.
- Kesimpulan: tidak ada perubahan yang diperlukan. Catatan: `AUDIT.md` lama (S2) masih menandai ini sebagai "perlu keputusan"; faktanya sudah tertangani di kode saat ini.

### P6. State upload di context global memicu re-render seluruh aplikasi
- Lokasi: `web/src/context/FileContext.jsx:1068` (nilai context), `web/src/context/FileContext.jsx:740` (update progres), provider `web/src/context/FileContext.jsx:1118`.
- Bukti:
```js
setUploads((prev) => prev.map((j) => (j.id === id ? { ...j, /* progress, speed, eta */ } : j))) // :740
...
const value = { items: sortedItems, rawItems: items, ..., uploads, ... }                        // :1068 objek baru tiap render
return <FileContext.Provider value={value}>{children}</FileContext.Provider>                    // :1118
```
- Fakta: `FileProvider` membungkus seluruh aplikasi. `value` dibuat ulang setiap render (tidak dimemoize), dan setiap event progres upload memanggil `setUploads` (banyak kali per detik).
- Dampak: setiap tick progres me-render ulang **semua** konsumen `useFiles()` — Drive, FileList, ContextMenuProvider, UploadTray, dsb. Saat upload besar, daftar file ikut re-render terus-menerus. Jank/INP buruk, rekonsiliasi DOM terbuang.
- Perbaikan: pisahkan `uploads`/`resumableUploads` ke context/store sendiri (`useSyncExternalStore` atau context terpisah) sehingga hanya `UploadTray`/`CapsuleToolbar` berlangganan; `useMemo` untuk `value`.

---

## Sedang

### P7. Cache pratinjau tidak pernah dibersihkan; satu berkas per lebar
- Lokasi: `internal/handler/preview_thumb.go:135`, `:142-181`, `:170`.
- Bukti:
```go
name := fmt.Sprintf("%d_%d_%d.%s", width, file.Size, file.UpdatedAt.Unix(), ext) // :135 kunci memuat width
...
entries, err := os.ReadDir(dir)                                                  // :170 scan tiap tulis
for _, entry := range entries {
    if name == base || !strings.HasPrefix(name, prefix) { continue }             // :176 hanya lebar yang sama
    os.Remove(...)
}
```
- Fakta: setiap lebar `?w=` (64–4096) menghasilkan berkas cache tersendiri per gambar; pembersihan hanya menyentuh lebar yang sama. `os.ReadDir` dijalankan setiap kali menulis cache.
- Dampak: direktori cache tumbuh tanpa batas seiring variasi lebar; tiap render menambah biaya scan direktori.
- Perbaikan: batasi ke satu–dua ukuran (mis. 256px), tambahkan eviction berbasis LRU/ukuran total, hindari `ReadDir` per-tulis.

### P8. Operasi subtree menulis satu baris per perintah SQL
- Lokasi: `internal/handler/file_rename.go:116-122` (rename), `internal/handler/file_rename.go:452-470` (copy).
- Bukti:
```go
for _, d := range descendants {                                  // rename
    tx.Model(&model.File{}).Where("id = ?", d.ID).
        Update("path", newPath+strings.TrimPrefix(d.Path, oldPath))  // satu UPDATE per baris
}
...
for _, d := range descendants {                                  // copy
    clone := d; ...
    tx.Create(&clone)                                            // satu INSERT per baris
}
```
- Dampak: subtree besar (folder dalam) → ribuan round-trip DB dalam satu transaksi; lambat dan menahan kunci tulis SQLite lebih lama.
- Perbaikan: satu `UPDATE` dengan penggantian prefix (mis. `substr`/`||`), atau batch per-N baris.
- Status: **diperbaiki** untuk rename, move, copy, trash, dan restore. Rename/move/trash/restore memakai satu `UPDATE` prefix-swap yang menghitung offset dalam *rune* (bukan byte) supaya nama multi-byte tidak terbelah — penting karena `substr` di SQLite maupun Postgres menghitung karakter; copy memakai `CreateInBatches`. `DeletePermanently`/`EmptyTrash` sudah batch sejak awal. Lihat **Status perbaikan**.

### P9. Pencarian memakai wildcard di depan
- Lokasi: `internal/handler/file_listing.go` (`Search`), `internal/database/search_index.go` (baru).
- Bukti (sebelum):
```go
pattern := "%" + escapeLike(query) + "%"
... Where("is_trashed = ? AND name LIKE ? ESCAPE '\\'", false, pattern).Limit(limit)
```
- Fakta: `%q%` tidak bisa memakai indeks B-tree (tidak ada indeks `name` pun). Dibatasi `limit` dan scope, tetapi tetap full scan dalam scope pengguna.
- Dampak: akun dengan banyak berkas → pencarian makin lambat seiring jumlah baris.
- Perbaikan: **FTS5 tokenizer `trigram`.** `internal/database/search_index.go` membuat tabel *external-content* `files_search USING fts5(name, content='files', content_rowid='rowid', tokenize='trigram')` plus tiga trigger (`_ai`/`_ad`/`_au AFTER UPDATE OF name`) yang menjaga indeks tetap sinkron di setiap jalur tulis — create, copy, rename, adopt — tanpa pemanggil perlu tahu indeks itu ada. `Search` menjadi `rowid IN (SELECT rowid FROM files_search WHERE name LIKE ? ESCAPE '\')`, yang **memakai** indeks (diverifikasi dengan `EXPLAIN QUERY PLAN`: `SCAN files_search VIRTUAL TABLE INDEX 0:L0`, bukan `SCAN files`). Untuk kueri < 3 karakter trigram tak punya apa pun untuk dipersempit, jadi LIKE langsung yang dipakai (hasil sama).
- Semantik dijaga persis sama dengan LIKE: case-fold ASCII, **tanpa** pelipatan diakritik (`cafe` ≠ `café`) — diuji di `internal/database/search_index_test.go`. Backfill baris lama sekali saja lewat marker `migration.fts_trigram.v1` (`INSERT INTO files_search(files_search) VALUES('rebuild')`).
- Build: FTS5 tidak ada di build bawaan mattn/go-sqlite3; tag **`sqlite_fts5`** kini dipakai di `Makefile` dan `Dockerfile`. Binary tanpa tag tetap jalan — indeks dilepas, trigger dibuang (agar insert tak gagal), dan `Search` jatuh ke LIKE; `SetupSearchIndex` mengembalikan `false` dan handler memilih jalur fallback. Postgres tetap LIKE.
- Status: **diperbaiki.** Tes: `internal/database/search_index_test.go`, `internal/handler/search_fts_test.go` (dengan `-tags sqlite_fts5`; tanpa tag tes di-skip otomatis).

### P10. `FolderTree` memuat seluruh folder scope setiap picker dibuka
- Lokasi: `internal/handler/file_listing.go:72-76`.
- Bukti:
```go
scoped(sc, h.db).Where("is_dir = ? AND is_trashed = ?", true, false).Order("path ASC").Find(&folders)
```
- Dampak: picker move/copy membangun pohon lengkap dari semua folder tiap kali dibuka; akun dengan ribuan folder terasa berat.
- Perbaikan: muat per level saat node diekspansi (lazy tree).
- Status: **bukan masalah saat ini.** `FolderTree` (`GET /api/files/folders/tree`, klien `fileApi.folderTree`) **tidak dipanggil di mana pun** di frontend — hanya terdefinisi di `web/src/utils/api.js`. Picker move/copy yang dulu memakainya sudah tidak ada; pindah folder kini lewat drag-and-drop dan Cut/Paste (`moveItems`/`pasteInto`). Endpoint tetap dipertahankan sebagai API, tetapi tidak ada beban pada jalur pengguna.

### P11. Assembly selalu menghitung sha256 walau checksum tidak diminta
- Lokasi: `internal/storage/local_chunked.go:212-213` (dan pemakaian di `:251-256`).
- Bukti:
```go
hasher := sha256.New()
multiWriter := io.MultiWriter(finalFile, hasher)   // hashing selalu aktif
...
if expectedChecksum != "" && actualChecksum != expectedChecksum { ... } // baru dibandingkan bila ada
```
- Fakta: transfer share sengaja tidak mengirim checksum, tetapi server tetap menghitung sha256 atas seluruh isi saat merakit.
- Dampak: CPU ekstra satu pass penuh untuk file besar (10 GB) yang tidak dipakai.
- Perbaikan: hanya bikin hasher/multi-writer bila `expectedChecksum != ""`.

### P12. Listener `scroll` global menutup menu pada setiap event
- Lokasi: `web/src/components/ContextMenuProvider.jsx:118-124`, `:558`.
- Bukti:
```js
const onReflow = () => closeMenu()                     // :118
window.addEventListener('scroll', onReflow, true)      // :124 capture
...
const value = { openMenu, openEmptyMenu, closeMenu }   // :558 objek baru tiap render
```
- Fakta: `closeMenu` melakukan `setMenu((p) => ({ ...p, visible: false }))`, dan listener `scroll` (capture) menyala untuk **setiap** scroll di mana pun, termasuk momentum scroll.
- Dampak: state update + re-render subtree pada setiap event scroll; karena `value` tidak dimemoize, semua konsumen context ikut re-render.
- Perbaikan: abaikan bila menu tidak terlihat (`if (!menu.visible) return`), dan `useMemo` untuk `value`.

### P13. `FileList` merender semua baris tanpa virtualisasi
- Lokasi: `web/src/components/FileList.jsx:212`.
- Bukti:
```jsx
{items.map((item) => { ... <div className="file-item file-row" ...> ... })}
```
- Dampak: folder berisi ribuan berkas membuat ribuan node DOM. (Sisi baik: kerja berat per-baris thumbnail sudah ditunda via IntersectionObserver, lihat `useInView`.)
- Perbaikan: virtualisasi/windowing daftar.

### P14. Parsing xlsx/mammoth di main thread
- Lokasi: `web/src/components/preview/ParsedViewers.jsx:149` (xlsx), `:243` (mammoth).
- Bukti:
```js
return { workbook: XLSX.read(data, { type: 'array' }), parseError: null }        // :149
import('mammoth/mammoth.browser').then((m) => m.convertToHtml({ arrayBuffer: data })) // :243
```
- Dampak: pemuatan pustaka sudah on-demand (bagus), tetapi parsing berjalan sinkron di main thread; spreadsheet/dokumen besar membekukan UI.
- Perbaikan: pindahkan parsing ke Web Worker.
- Catatan: `mammoth/mammoth.browser` memakai `DOMParser`/`document` (tidak ada di Web Worker), jadi hanya `xlsx` yang aman dipindah apa adanya.
- Status: **diperbaiki untuk `xlsx`.** `SheetViewer` menjalankan `XLSX.read` + `sheet_to_json` di `web/src/workers/sheetWorker.js` dan menerima maksimal 500 baris × 80 kolom per lembar; `mammoth` tetap di main thread.

### P17. Pencocokan subtree/anak memakai wildcard di depan → `SCAN` tanpa indeks
- Lokasi: listing `internal/handler/file.go:168-178`; adopsi `internal/handler/file_adopt.go:47,171`; browse share `internal/handler/share_browse.go:170`; subtree `internal/handler/file_query.go` (`subtreeMatch`, `whereDescendants`, `rewriteDescendantPaths`); trash/restore `internal/handler/file_trash.go`.
- Bukti:
```go
query = query.Where("path LIKE ? ESCAPE '\\'", pattern) // pattern = "dir/%"
```
- Fakta: `LIKE 'dir/%'` berawalan wildcard, sehingga SQLite tidak dapat memakai indeks `path` dan memakai `SCAN files`. **Diverifikasi** dengan `EXPLAIN QUERY PLAN`: `LIKE 'dir/%'` → `SCAN files`; sedangkan `path >= 'dir/' AND path < 'dir0'` → `SEARCH files USING INDEX idx_files_path_unique (path>? AND path<?)`. Dampak: setiap membuka folder (dan setiap adopsi entri disk) memindai subtree rumah — atau seluruh tabel bagi pengguna tanpa scope (admin) — bukan hanya isi folder. Karena `LIKE` juga melipat huruf besar/kecil ASCII, prefix bisa ikut mencocokkan saudara yang hanya beda kapitalisasi.
- Perbaikan: ganti dengan rentang setengah-terbuka `[dir+"/", dir+"0")` — batas byte yang sama dengan `scope.ScopeRange` — yang memakai indeks `path` dan membandingkan case-sensitif. Status: **diperbaiki** (lihat Status perbaikan; tes `subtree_range_test.go`).

---

## Rendah–Sedang

### P15. `ListFiles` = listing disk + query DB + adopsi tiap buka folder
- Lokasi: `internal/handler/file.go:142-179`; adopsi di `internal/handler/file_adopt.go:41`.
- Fakta: tiap listing membaca isi direktori dari disk (`h.storage.List`), lalu `adoptDirectoryEntries` dapat menyisipkan baris untuk entri yang belum punya row, lalu query DB.
- Dampak: biaya stat + kemungkinan tulis per listing; pada folder besar, O(n) operasi. Ini pilihan desain (disk = sumber kebenaran), bukan bug.
- Perbaikan: batasi adopsi/batch, atau cache hasil listing.

### P16. `StorageStats` = tiga query agregat terpisah
- Lokasi: `internal/handler/file_listing.go:231-239`.
- Fakta: dua `COUNT(*)` + satu `SUM(size)`.
- Koreksi: premis "dipanggil setiap selesai upload (lewat `reloadUsage`)" **sudah tidak berlaku**. Komentar di `web/src/context/FileContext.jsx:277-284` mencatat bahwa `/files/stats` justru **dihapus** dari jalur upload; `reloadUsage` kini memanggil listing + `refreshUser`, bukan StorageStats. Saya verifikasi: `fileApi.stats()` → `/files/stats` **tidak dipanggil di mana pun** (yang dipakai dashboard admin adalah `/admin/stats`, `GetStats`/`GetStorageStats`).
- Status: **bukan masalah.** Endpoint praktis tak terpakai di jalur pengguna; tidak perlu dioptimasi. Kalau kelak dipakai lagi, gabungkan menjadi satu query agregat bersyarat.

---

## Yang sudah baik (pertahankan)

- **SQLite**: WAL + `busy_timeout=10000`, pool 25/5 (`internal/database/database.go:44,89-90`); ada pengukuran WAL di komentar.
- **Range/resume**: unduhan dan pratinjau menjawab `Range` + `Accept-Ranges` (`internal/handler/file.go:498-518`, `internal/handler/preview.go:202-245`); `http.ServeContent` untuk thumbnail.
- **ZIP dialirkan**, bukan disusun di memori (`internal/handler/file_folder_download.go:186`).
- **Durabilitas hemat**: tidak ada `fsync` per chunk (rasional jelas), assembly `fsync` sekali + `syncDir` (`internal/storage/local_chunked.go:95-103,260-277`).
- **Pemisahan bundel**: `Admin`/`ShareView`/`NotFound` lazy (`web/src/App.jsx:22-24`), xlsx di worker on-demand, mammoth on-demand, sourcemap dimatikan (`web/vite.config.js:34`).
- **Rate limiter** menyapu entri kedaluwarsa (tanpa kebocoran memori) (`internal/middleware/auth.go:276-282`); refresh token dideduplikasi satu penerbangan.
- **Thumbnail** memakai `ServeContent` (If-Modified-Since/Range) dan `IntersectionObserver` menunda kerja per-baris (`web/src/hooks/useInView.js`).
- **Cache-Control**: `immutable` untuk aset ber-hash, `no-store` untuk shell (`cmd/server/main.go:485-490,543`).

---

## Rencana prioritas (rasio dampak/biaya tertinggi dahulu)

1. **Pipeline thumbnail (P1, P2, P7)** — ✅ P1 + P7. P2 dimitigasi: batas piksel 64 MP + concurrency 2 (decoder ber-skala tetap ditunda).
2. **Kompresi respons (P3)** — ✅ middleware gzip, rute transfer di-skip.
3. **Re-render frontend (P6, P12)** — ✅ P6 (pisah context) + P12 (guard scroll listener + memoize value).
4. **Timeout transfer (P5)** — ✅ ternyata sudah tertangani (`liftTransferDeadlines`); audit awal keliru menandainya.
5. **DB (P4, P8, P9, P11, P17)** — ✅ P4 + P8 + P9 + P11 + P17. P9 memakai indeks FTS5 trigram (tag `sqlite_fts5` di Makefile/Dockerfile) dengan fallback LIKE.
6. **Render daftar (P13)** — ✅ `content-visibility` pada baris daftar. **Parsing spreadsheet (P14)** — ✅ SheetJS di Web Worker; mammoth tetap main thread. ⏳ P15 (listing disk + adopsi) tetap rekomendasi.
7. **Bukan masalah lagi** — P5 (sudah tertangani di kode), P10 & P16 (endpoint tidak dipakai frontend lagi).

---

## Batasan

- Audit **baca-saja**; tidak ada berkas yang diubah dan tidak ada benchmark baru dijalankan. Tingkat keparahan = penilaian berbasis kode.
- Angka yang dikutip (mis. WAL, ukuran bundle) berasal dari komentar kode/artefak build yang ada, bukan hasil pengukuran ulang untuk laporan ini.
- Performa jalur PostgreSQL belum diuji (jalur SQLite yang aktif di preview); beberapa temuan DB (indeks, LIKE) bisa berbeda di Postgres.
