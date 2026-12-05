package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/yuarcloud/yuarcloud/internal/model"
)

// Public tus 1.0 upload into a write-enabled shared folder.
//
// Same shape as the chunked share upload in share_upload_chunked.go: the link
// is validated, its owner and the shared folder are parked on the request, and
// the authenticated engine does the rest. A visitor then gets the resumable
// transport the signed-in page uses — an interrupted upload continues from the
// server's offset instead of starting from zero — without a second copy of the
// protocol that would drift from the signed-in one the first time either side
// changed.
//
// The link is re-validated on every request, so revoking it stops an upload
// already in flight, exactly as the chunked path does.

// CreateShareTus starts a resumable upload inside the shared folder.
func (h *ShareHandler) CreateShareTus(c *gin.Context) {
	if !h.shareUploadContext(c) {
		return
	}
	h.files.TusCreate(c)
}

// HeadShareTus answers how much of a visitor's upload the server already has.
func (h *ShareHandler) HeadShareTus(c *gin.Context) {
	if !h.shareTusSession(c) {
		return
	}
	h.files.TusHead(c)
}

// PatchShareTus appends bytes to a visitor's upload.
func (h *ShareHandler) PatchShareTus(c *gin.Context) {
	if !h.shareTusSession(c) {
		return
	}
	h.files.TusPatch(c)
}

// StatusShareTus reports a visitor's progress and, once assembly finishes, the
// created file record.
func (h *ShareHandler) StatusShareTus(c *gin.Context) {
	if !h.shareTusSession(c) {
		return
	}
	h.files.TusStatus(c)
}

// DeleteShareTus drops an upload a visitor abandoned.
func (h *ShareHandler) DeleteShareTus(c *gin.Context) {
	if !h.shareTusSession(c) {
		return
	}
	h.files.TusDelete(c)
}

// shareTusSession confines an operation on an existing tus upload to the shared
// folder, the way shareUploadSession does for the chunked engine.
//
// The engine looks a session up by its owner and id. A visitor is not that
// owner, so without this check the only thing between the link and every other
// upload the owner has in flight would be the secrecy of a UUID. The target
// path is the session's one durable fact, and the share scope is exactly the
// boundary the link grants.
func (h *ShareHandler) shareTusSession(c *gin.Context) bool {
	if !h.shareUploadContext(c) {
		return false
	}

	var session model.TusUpload
	if err := h.db.First(&session, "id = ?", c.Param("uploadId")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "upload session not found"})
		return false
	}
	if !reqScope(c).Contains(session.TargetPath) {
		c.JSON(http.StatusNotFound, gin.H{"error": "upload session not found"})
		return false
	}
	return true
}
