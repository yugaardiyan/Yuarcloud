package handler

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yuarcloud/yuarcloud/internal/middleware"
	"github.com/yuarcloud/yuarcloud/internal/model"
	"github.com/yuarcloud/yuarcloud/internal/share"
	"github.com/yuarcloud/yuarcloud/internal/storage"
	"gorm.io/gorm"
)

type ShareHandler struct {
	db           *gorm.DB
	shareService *share.ShareService
	storage      storage.StorageBackend
	// thumbs renders downscaled previews; nil disables the optimisation. See
	// FileHandler.SetThumbService.
	thumbs *ThumbService
	// files is the authenticated upload engine, reused by the public chunked
	// upload so the two paths cannot drift. See SetFileHandler.
	files *FileHandler
}

func NewShareHandler(db *gorm.DB, shareService *share.ShareService, store storage.StorageBackend) *ShareHandler {
	return &ShareHandler{
		db:           db,
		shareService: shareService,
		storage:      store,
	}
}

// SetThumbService enables generated previews for shared files. Shared with the
// FileHandler's instance so both draw from one render budget and one cache.
func (h *ShareHandler) SetThumbService(thumbs *ThumbService) {
	h.thumbs = thumbs
}

// Read through storage, not a copy taken at construction — see the note on
// FileHandler.maxFileSize.
func (h *ShareHandler) maxFileSize() int64 { return h.storage.GetLimits().MaxFileSize() }

func (h *ShareHandler) CreateShare(c *gin.Context) {
	userID, _ := middleware.GetUserID(c)

	var req struct {
		// A single share keeps sending file_id; a multi-item share sends
		// file_ids and ignores file_id. Both are accepted so old clients keep
		// working and the new dialog has one shape to build.
		FileID     *uuid.UUID  `json:"file_id"`
		FileIDs    []uuid.UUID `json:"file_ids"`
		Password   string      `json:"password"`
		ExpiryDays int         `json:"expiry_days"`
		MaxViews   int         `json:"max_views"`
		Permission string      `json:"permission"`
		// UploadPolicy is "anyone" (default) or "users"; only meaningful on a
		// write share. The service normalises anything else to "anyone".
		UploadPolicy string `json:"upload_policy"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	requested := req.FileIDs
	if len(requested) == 0 && req.FileID != nil {
		requested = []uuid.UUID{*req.FileID}
	}
	// Deduplicate while keeping the selection order: that order is what the
	// public page lists, so a Set's arbitrary order cannot be used here.
	ids := make([]uuid.UUID, 0, len(requested))
	seen := make(map[uuid.UUID]struct{}, len(requested))
	for _, id := range requested {
		if id == uuid.Nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "file_id or file_ids is required"})
		return
	}
	if len(ids) > 100 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "at most 100 items can be shared at once"})
		return
	}

	// is_trashed is part of the lookup. It was not: a folder moved to the trash
	// still had its row, so a share was created pointing at it, and the link
	// went on serving the folder from the trash to anyone holding it — public
	// access to bytes the owner believed they had put away. Restore put the
	// folder back and the link silently started serving the live tree too.
	//
	// No owner filter: a member of a shared home may offer a link to any live
	// file inside it, the way every action on a shared drive does. The scope
	// confines the lookup to the caller's own subtree — a file outside it (or
	// a trashed one) comes back as not found, which is the same answer a
	// non-owner used to get.
	var files []model.File
	if err := scoped(reqScope(c), h.db).
		Where("id IN ? AND is_trashed = ?", ids, false).
		Find(&files).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load files"})
		return
	}
	if len(files) != len(ids) {
		// One missing id fails the whole request: a link that silently opens
		// only part of what was picked is worse than being told to reselect.
		c.JSON(http.StatusNotFound, gin.H{"error": "one or more files were not found"})
		return
	}
	byID := make(map[uuid.UUID]model.File, len(files))
	for _, f := range files {
		byID[f.ID] = f
	}
	first := byID[ids[0]]

	// "Read & write" is a folder-only feature; reject the rest early so the
	// visitor never lands on a share that promises uploads into a file.
	// A multi-item link has no single destination, so it is read-only too.
	if req.Permission == share.PermissionWrite && (len(ids) > 1 || !first.IsDir) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "read & write sharing is only available for a single folder"})
		return
	}

	ctx := c.Request.Context()
	shareLink, err := h.shareService.CreateShareFiles(ctx, userID, ids, req.Password, req.ExpiryDays, req.MaxViews, req.Permission, req.UploadPolicy)
	if err != nil {
		if err == share.ErrShareAlreadyExists {
			c.JSON(http.StatusConflict, gin.H{"error": "a share link already exists for one of these items. Delete it first."})
			return
		}
		if err == share.ErrPasswordRequired {
			c.JSON(http.StatusBadRequest, gin.H{"error": "this server requires a password on every share link"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create share link"})
		return
	}

	url := h.shareService.ShareURL(shareLink.Token, c.Request)

	displayName := first.Name
	auditText := "Created share link for: " + first.Name
	if len(ids) > 1 {
		displayName = fmt.Sprintf("%d items", len(ids))
		auditText = fmt.Sprintf("Created share link for %d items", len(ids))
	}
	logAudit(h.db, c, userID, "create_share", "share", &shareLink.ID, auditText)

	c.JSON(http.StatusCreated, model.ShareLinkResponse{
		ID:           shareLink.ID,
		FileID:       shareLink.FileID,
		ItemCount:    len(ids),
		FileName:     displayName,
		Token:        shareLink.Token,
		URL:          url,
		ExpiresAt:    shareLink.ExpiresAt,
		MaxViews:     shareLink.MaxViews,
		ViewCount:    shareLink.ViewCount,
		IsActive:     shareLink.IsActive,
		Permission:   shareLink.Permission,
		Status:       share.Status(shareLink),
		HasPassword:  shareLink.PasswordHash != "",
		UploadPolicy: shareLink.UploadPolicy,
		CreatedAt:    shareLink.CreatedAt,
	})
}

func (h *ShareHandler) GetShares(c *gin.Context) {
	userID, _ := middleware.GetUserID(c)

	page := 1
	pageSize := 20
	if p := c.Query("page"); p != "" {
		fmt.Sscanf(p, "%d", &page)
	}
	if ps := c.Query("page_size"); ps != "" {
		fmt.Sscanf(ps, "%d", &pageSize)
	}
	// A zero/negative page or a huge page_size used to reach GORM directly:
	// Limit(-1) disables the limit and returns the whole table, and a negative
	// offset is an error. Keep both inside a sane window.
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	} else if pageSize > 100 {
		pageSize = 100
	}

	var fileID *uuid.UUID
	if raw := c.Query("file_id"); raw != "" {
		parsed, parseErr := uuid.Parse(raw)
		if parseErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid file_id"})
			return
		}
		fileID = &parsed
	}

	ctx := c.Request.Context()
	shares, total, err := h.shareService.GetUserShares(ctx, userID, page, pageSize, fileID)
	if err != nil {
		c.Error(err) //nolint:errcheck
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get shares"})
		return
	}

	// An empty (non-nil) slice marshals to "[]". A nil slice would become
	// "null", which some clients then can't iterate over.
	response := make([]model.ShareLinkResponse, 0, len(shares))
	for _, s := range shares {
		name, count := shareDisplayName(s)
		response = append(response, model.ShareLinkResponse{
			ID:           s.ID,
			FileID:       s.FileID,
			ItemCount:    count,
			FileName:     name,
			Token:        s.Token,
			URL:          h.shareService.ShareURL(s.Token, c.Request),
			ExpiresAt:    s.ExpiresAt,
			MaxViews:     s.MaxViews,
			ViewCount:    s.ViewCount,
			IsActive:     s.IsActive,
			Permission:   s.Permission,
			Status:       share.Status(s),
			HasPassword:  s.PasswordHash != "",
			UploadPolicy: s.UploadPolicy,
			CreatedAt:    s.CreatedAt,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"shares":   response,
		"total":    total,
		"page":     page,
		"pageSize": pageSize,
	})
}

func (h *ShareHandler) DeleteShare(c *gin.Context) {
	userID, _ := middleware.GetUserID(c)
	shareID := c.Param("id")
	parsed, err := uuid.Parse(shareID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid share id"})
		return
	}

	ctx := c.Request.Context()
	if err := h.shareService.DeleteShare(ctx, userID, parsed); err != nil {
		if errors.Is(err, share.ErrShareNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "share link not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to delete share"})
		return
	}

	logAudit(h.db, c, userID, "delete_share", "share", &parsed, "Deleted share link")

	c.JSON(http.StatusOK, gin.H{"message": "share deleted"})
}

// writeShareAccessError maps a ValidateShare error to its HTTP response and
// writes it, so the public endpoints (access, download, upload) can stay in
// sync without drifting.
func (h *ShareHandler) writeShareAccessError(c *gin.Context, err error) {
	switch err {
	case share.ErrShareNotFound:
		c.JSON(http.StatusNotFound, gin.H{"error": "share link not found"})
	case share.ErrShareExpired:
		c.JSON(http.StatusGone, gin.H{"error": "share link expired"})
	case share.ErrShareInactive:
		c.JSON(http.StatusForbidden, gin.H{"error": "share link inactive"})
	case share.ErrShareMaxViews:
		c.JSON(http.StatusForbidden, gin.H{"error": "share link max views reached"})
	case share.ErrInvalidPassword:
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid password", "requires_password": true})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to access share"})
	}
}

// foldersFirst orders a public listing the way a drive listing reads: folders
// above files. A stable sort keeps the owner's chosen order inside each group,
// so the list stays predictable while still leading with the folders.
func foldersFirst(files []model.File) {
	sort.SliceStable(files, func(i, j int) bool {
		return files[i].IsDir && !files[j].IsDir
	})
}

// shareDisplayName is the label every listing and preview uses for a link.
// A multi-item link is named by its size; the individual names would not fit
// in a table cell and would say nothing a count does not.
func shareDisplayName(s *model.ShareLink) (string, int) {
	if len(s.Items) > 1 {
		return fmt.Sprintf("%d items", len(s.Items)), len(s.Items)
	}
	return s.File.Name, 1
}

// Public share access (no auth required)
func (h *ShareHandler) AccessShare(c *gin.Context) {
	token := c.Param("token")
	password := c.Query("password")

	ctx := c.Request.Context()
	shareLink, err := h.shareService.ValidateShare(ctx, token, password)
	if err != nil {
		h.writeShareAccessError(c, err)
		return
	}

	shareLink.ViewCount++

	files := share.LiveShareFiles(shareLink)
	if len(files) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is no longer available"})
		return
	}
	// The public page is a listing, so folders lead. This is also the order
	// the browse endpoint uses for the children of any folder.
	foldersFirst(files)

	// Whether uploads are open to this caller: a write link, plus either an
	// open policy or a signed-in account for a "users" link. Computed here so
	// the page can draw a sign-in affordance instead of a dropzone that would
	// only 401 when the visitor tried it.
	_, authed := middleware.GetUserID(c)
	uploadAllowed := shareLink.Permission == share.PermissionWrite &&
		(shareLink.UploadPolicy != share.UploadPolicyUsers || authed)

	// The whole set travels with the card so a multi-item link can render its
	// list immediately, without a second round trip or a special endpoint.
	items := make([]model.FileResponse, 0, len(files))
	for i := range files {
		items = append(items, fileResponseOf(&files[i]))
	}
	name, count := shareDisplayName(shareLink)

	c.JSON(http.StatusOK, gin.H{
		"file":   items[0],
		"items":  items,
		"bundle": len(files) > 1,
		// upload_allowed reflects this request's identity, so a "users" link
		// shows the dropzone to a signed-in visitor and a sign-in prompt to
		// everyone else.
		"upload_allowed": uploadAllowed,
		"share": model.ShareLinkResponse{
			ID:           shareLink.ID,
			FileID:       shareLink.FileID,
			ItemCount:    count,
			FileName:     name,
			Token:        shareLink.Token,
			URL:          h.shareService.ShareURL(shareLink.Token, c.Request),
			ExpiresAt:    shareLink.ExpiresAt,
			MaxViews:     shareLink.MaxViews,
			ViewCount:    shareLink.ViewCount,
			IsActive:     shareLink.IsActive,
			Permission:   shareLink.Permission,
			Status:       share.Status(shareLink),
			HasPassword:  shareLink.PasswordHash != "",
			UploadPolicy: shareLink.UploadPolicy,
			CreatedAt:    shareLink.CreatedAt,
		},
	})
}

func (h *ShareHandler) DownloadSharedFile(c *gin.Context) {
	// Shared files are streamed, including folder zips built on the fly.
	liftTransferDeadlines(c)

	token := c.Param("token")
	password := c.Query("password")

	ctx := c.Request.Context()
	shareLink, err := h.shareService.ValidateShare(ctx, token, password)
	if err != nil {
		h.writeShareAccessError(c, err)
		return
	}

	roots := share.LiveShareFiles(shareLink)
	if len(roots) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is no longer available"})
		return
	}

	// No path on a multi-item link means the whole set, delivered as one zip —
	// the same shape the owner gets from the Drive's batch download.
	p, pathOK := cleanSharePath(c.Query("path"))
	if !pathOK {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is no longer available"})
		return
	}
	if len(roots) > 1 && p == "" {
		// The cap is enforced in this UPDATE, not in the earlier read. Ignoring
		// its error let every concurrent request that passed ValidateShare stream
		// the bundle: the losers matched no row, were told the limit was spent,
		// and were served anyway.
		if err := h.shareService.IncrementViewCount(ctx, shareLink.ID); err != nil {
			h.writeShareAccessError(c, err)
			return
		}
		h.streamBundleZip(c, roots)
		return
	}

	// A `path` inside any shared folder selects one of its children; without
	// one this is the shared item itself. Same scoping for files and folders,
	// so a browse row can download or preview in place.
	file, ok := h.shareTargetIn(c, roots)
	if !ok {
		return
	}

	// The cap is enforced in this UPDATE, not in the earlier read. Ignoring its
	// error let every concurrent request that passed ValidateShare stream the
	// file: the losers matched no row, were told the limit was spent, and were
	// served anyway.
	if err := h.shareService.IncrementViewCount(ctx, shareLink.ID); err != nil {
		h.writeShareAccessError(c, err)
		return
	}

	if file.IsDir {
		h.streamFolderZip(c, *file)
		return
	}

	reader, err := h.storage.Read(ctx, file.Path)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is no longer available"})
		return
	}
	defer reader.Close()

	size := file.Size
	if info, statErr := h.storage.Stat(ctx, file.Path); statErr == nil && !info.IsDir {
		size = info.Size
	}

	c.Header("Content-Disposition", contentDisposition("attachment", file.Name))
	c.Header("Content-Type", file.MimeType)
	c.Header("Content-Length", fmt.Sprintf("%d", size))
	c.DataFromReader(http.StatusOK, size, file.MimeType, reader, nil)
}

// PreviewSharedFile streams a shared file inline so a visitor can view it in
// the browser instead of saving it. Same body as the authenticated preview —
// inline disposition plus Range support — and, like that one, it does not bump
// the view counter: previewing a PDF or scrubbing a video would otherwise burn
// through a view-limited link in seconds.
func (h *ShareHandler) PreviewSharedFile(c *gin.Context) {
	// Inline previews stream like the authenticated ones.
	liftTransferDeadlines(c)

	token := c.Param("token")
	password := c.Query("password")

	ctx := c.Request.Context()
	shareLink, err := h.shareService.ValidateShare(ctx, token, password)
	if err != nil {
		h.writeShareAccessError(c, err)
		return
	}

	// Like the download endpoint, `path` can point at a row inside the shared
	// folder, which is what the browse list uses to preview in place.
	target, ok := h.shareTargetIn(c, share.LiveShareFiles(shareLink))
	if !ok {
		return
	}

	// The downscaled copy matters here as much as on the signed-in path, so a
	// visitor on a slow link is not made to pull the original. It is not marked
	// cacheable, though: a share can be revoked, and a copy in the browser would
	// outlive the revocation.
	if h.thumbs != nil {
		if handled, _ := h.thumbs.ServeThumb(c, target, previewWidth(c.Query("w")), false); handled {
			return
		}
	}

	serveInline(c, h.storage, target, false)
}

// streamBundleZip streams every item of a multi-item link as one archive.
// Folders keep their internal tree under their own name, and two files with
// the same name in different folders get a numeric suffix instead of
// overwriting each other in the flat top level.
func (h *ShareHandler) streamBundleZip(c *gin.Context, items []model.File) {
	c.Header("Content-Disposition", contentDisposition("attachment", "shared-items.zip"))
	c.Header("Content-Type", "application/zip")

	zw := zip.NewWriter(c.Writer)
	defer zw.Close()

	ctx := c.Request.Context()
	taken := make(map[string]struct{}, len(items))
	for _, file := range items {
		if file.IsDir {
			rootName := uniqueZipName(taken, file.Name, true)
			entries, err := h.storage.List(ctx, file.Path)
			if err != nil {
				continue
			}
			writeZipTree(ctx, h.storage, zw, entries, rootName)
			continue
		}
		reader, err := h.storage.Read(ctx, file.Path)
		if err != nil {
			continue
		}
		outName := uniqueZipName(taken, file.Name, false)
		out, err := zw.Create(outName)
		if err != nil {
			reader.Close()
			continue
		}
		if _, err := io.Copy(out, reader); err != nil {
			reader.Close()
			continue
		}
		reader.Close()
	}
}

// streamFolderZip streams a shared folder to the visitor as a ZIP archive.
//
// The disk is the source of truth, not the rows: a shared folder can contain
// descendants that no authenticated listing has adopted yet, and the visitor
// must still receive them. The link's path prefix already confines the walk to
// the owner's tree; writeFolderZip skips symlinks and unreadable entries.
func (h *ShareHandler) streamFolderZip(c *gin.Context, folder model.File) {
	c.Header("Content-Disposition", contentDisposition("attachment", folder.Name+".zip"))
	c.Header("Content-Type", "application/zip")

	zw := zip.NewWriter(c.Writer)
	defer zw.Close()
	writeFolderZip(c.Request.Context(), h.storage, zw, folder.Path)
}

// ShareUpload lets a visitor push a file into a write-enabled shared folder
// without an account. The file lands inside the shared folder and is owned
// by the link's creator, exactly as if they had uploaded it themselves.
func (h *ShareHandler) ShareUpload(c *gin.Context) {
	// A visitor may be on a slower link than the owner; the body still gets
	// the same treatment as an authenticated upload.
	liftTransferDeadlines(c)

	token := c.Param("token")
	password := c.Query("password")

	ctx := c.Request.Context()
	shareLink, err := h.shareService.ValidateShare(ctx, token, password)
	if err != nil {
		h.writeShareAccessError(c, err)
		return
	}

	if shareLink.Permission != share.PermissionWrite {
		c.JSON(http.StatusForbidden, gin.H{"error": "share link is read-only"})
		return
	}
	if !shareLink.File.IsDir {
		c.JSON(http.StatusBadRequest, gin.H{"error": "share target is not a folder"})
		return
	}
	if !guestUploadAllowed(c, shareLink) {
		return
	}

	fileHeader, err := c.FormFile("file")
	if err != nil {
		writeUploadReadError(c, err, "no file provided")
		return
	}

	ownerID := shareLink.UserID
	parentFolder := shareLink.File

	// The name goes through the same validation as an authenticated upload.
	// This endpoint is public — anyone holding the token reaches it with no
	// account — and it was the only upload path that used the raw multipart
	// filename. Go's multipart parser applies filepath.Base, so a forward slash
	// cannot escape, but "." and ".." and control characters could still reach
	// the files table and from there into Content-Disposition headers.
	safeName, ok := safeFilename(fileHeader.Filename)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid filename"})
		return
	}
	targetPath := strings.TrimPrefix(filepath.Join(parentFolder.Path, safeName), "/")

	if max := h.maxFileSize(); max > 0 && fileHeader.Size > max {
		// 413, not 400: the request is well-formed, the payload is simply
		// too big. 400 tells a client it sent something the server could not
		// parse, which is not true and sends the caller looking for a syntax
		// error that does not exist.
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "file too large"})
		return
	}

	// A visitor holds no account, so the upload is charged to the link's owner —
	// and that owner's quota has to be consulted before the bytes land, not
	// after. Enforcing it only behind the login would leave the share link as a
	// way around the limit entirely, which is the whole point of a quota.
	// In-flight chunked sessions count too, for the same reason: without it the
	// owner can reserve the quota through the authenticated path and spend the
	// remainder here, and each check passes on its own.
	over, by := quotaExceeded(h.db, ownerID, fileHeader.Size, inflightUploadBytes(h.db, ownerID))
	if over {
		body := gin.H{"error": "storage quota exceeded", "quota": true}
		if by > 0 {
			body["short_by"] = by
		}
		c.JSON(http.StatusInsufficientStorage, body)
		return
	}

	// An occupied name is refused before a byte is written.
	//
	// This path writes with os.Create, which truncates, and the insert below
	// fails on the unique path index - so uploading a name that already existed
	// used to destroy the owner's bytes and then delete the file outright while
	// its row stayed behind. A public link could erase a file by re-uploading
	// its name. Both checks are needed: the row catches files the app knows
	// about, the disk catches leftovers and anything placed there by hand.
	var occupied int64
	if err := h.db.Model(&model.File{}).Where("path = ?", targetPath).Count(&occupied).Error; err == nil && occupied > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "an item with that name already exists here"})
		return
	}
	if exists, err := h.storage.Exists(ctx, targetPath); err == nil && exists {
		c.JSON(http.StatusConflict, gin.H{"error": "an item with that name already exists here"})
		return
	}

	src, err := fileHeader.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to open uploaded file"})
		return
	}
	defer src.Close()

	if err := h.storage.Write(ctx, targetPath, src, fileHeader.Size); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save file"})
		return
	}

	mimeType := fileHeader.Header.Get("Content-Type")
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = mime.TypeByExtension(filepath.Ext(safeName))
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	file := &model.File{
		UserID:      ownerID,
		ParentID:    &parentFolder.ID,
		Name:        safeName,
		Path:        targetPath,
		Size:        fileHeader.Size,
		MimeType:    mimeType,
		IsDir:       false,
		StorageType: "local",
		StoragePath: targetPath,
	}
	if err := h.db.Create(file).Error; err != nil {
		// Only remove bytes this request owns. If a concurrent request managed
		// to register the same path first, its row is live and its bytes must
		// survive this request's failure.
		var rows int64
		h.db.Model(&model.File{}).Where("path = ?", targetPath).Count(&rows)
		if rows == 0 {
			h.storage.Remove(ctx, targetPath)
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create file record"})
		return
	}

	// Charge the upload to the link owner's quota.
	h.db.Model(&model.User{}).Where("id = ?", ownerID).UpdateColumn("used_bytes", gorm.Expr("used_bytes + ?", fileHeader.Size))

	logAudit(h.db, c, ownerID, "share_upload", "file", &file.ID, fmt.Sprintf("Uploaded via share link: %s", safeName))

	c.JSON(http.StatusCreated, model.ToFileResponse(file))
}
