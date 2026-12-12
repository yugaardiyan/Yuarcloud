package model

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// generateUUID assigns a v4 UUID when the primary key is still the nil value.
// SQLite has no auto-increment or column default for uuid columns, so without
// this every insert would store 00000000-0000-0000-0000-000000000000.
//
// Kept as a plain function (not an embedded struct) because embedding a struct
// with an unexported type breaks GORM's foreign-key relation resolution.
func generateUUID(id *uuid.UUID) {
	if *id == uuid.Nil {
		*id = uuid.New()
	}
}

type User struct {
	ID uuid.UUID `gorm:"type:uuid;primary_key" json:"id"`
	// Uniqueness is enforced over *live* accounts only. A plain unique index
	// would keep a soft-deleted row's username reserved forever, so the name
	// stayed unusable while the Users table — which filters deleted rows out —
	// showed no trace of who was holding it. Deleting an account now hands the
	// name back, which is what deleting an account is supposed to mean.
	Username     string `gorm:"uniqueIndex:idx_users_username,where:deleted_at IS NULL;size:50;not null" json:"username"`
	Email        string `gorm:"uniqueIndex:idx_users_email,where:deleted_at IS NULL;size:100" json:"email"`
	PasswordHash string `gorm:"size:255;not null" json:"-"`
	DisplayName  string `gorm:"size:100" json:"display_name"`
	AvatarURL    string `gorm:"size:500" json:"avatar_url"`
	Role         string `gorm:"size:20;default:'user'" json:"role"`     // admin, user
	QuotaBytes   int64  `gorm:"default:21474836480" json:"quota_bytes"` // 20GB default; 0 = unlimited
	UsedBytes    int64  `gorm:"default:0" json:"used_bytes"`
	// HomePath confines the user to a subtree of the storage root, the way
	// FileBrowser scopes a user to a home directory. Empty means the storage
	// root, i.e. no confinement. Two users sharing a HomePath see the same
	// files; a user given their own folder gets a private one.
	HomePath string `gorm:"size:1000;default:''" json:"home_path"`
	IsActive bool   `gorm:"default:true" json:"is_active"`
	// TokenVersion is embedded in every issued token and bumped whenever the
	// account's authority changes — password, role, deactivation. A token
	// carrying an older version is refused.
	//
	// Without it, changing a password was not revocation. Every outstanding
	// access token kept working for its full 24h, every refresh token for 168h,
	// and because refresh mints a new pair from the old one, a stolen refresh
	// token granted perpetual access — which is exactly the session an incident
	// responder needs to be able to cut off.
	TokenVersion int `gorm:"default:0" json:"-"`
	// MustRotatePass is set on the account seeded from the shipped default
	// credential and cleared only by a real password change. While it is set the
	// account can do nothing but change its password — the server still runs,
	// because refusing to boot would strand an operator who cannot reach the
	// panel in the first place.
	MustRotatePass bool           `gorm:"column:must_rotate_pass;default:false" json:"must_rotate_password"`
	LastLoginAt    *time.Time     `json:"last_login_at"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `gorm:"index" json:"-"`
}

func (u *User) BeforeCreate(*gorm.DB) error {
	generateUUID(&u.ID)
	return nil
}

func (User) TableName() string {
	return "users"
}

type File struct {
	ID       uuid.UUID  `gorm:"type:uuid;primary_key" json:"id"`
	UserID   uuid.UUID  `gorm:"type:uuid;index;not null" json:"user_id"`
	ParentID *uuid.UUID `gorm:"type:uuid;index" json:"parent_id"`
	Name     string     `gorm:"size:255;not null" json:"name"`
	Path     string     `gorm:"size:1000;not null;index" json:"path"`
	Size     int64      `gorm:"default:0" json:"size"`
	// QuotaCharged records whether Size was added to the owner's used_bytes.
	// A nil value means "created by the application", whose rows have always
	// been charged; the column default is true. Rows adopted from files that
	// were already on disk are explicitly false, so browsing an existing
	// library does not retroactively consume the account's quota and deleting
	// one of those files cannot release bytes that were never charged.
	QuotaCharged *bool  `gorm:"default:true" json:"-"`
	MimeType     string `gorm:"size:100" json:"mime_type"`
	// TakenAt is the capture time read from an image's EXIF (DateTimeOriginal).
	// Nil means the file is not an image, carries no EXIF, or has not been
	// indexed yet; the photo timeline falls back to UpdatedAt then.
	TakenAt *time.Time `gorm:"index" json:"taken_at"`
	// IsFavorite is the owner's star. It filters the timeline, it does not
	// order it.
	IsFavorite   bool           `gorm:"default:false;index" json:"is_favorite"`
	IsDir        bool           `gorm:"default:false;index" json:"is_dir"`
	Checksum     string         `gorm:"size:64" json:"checksum"` // SHA256
	StorageType  string         `gorm:"size:20;default:'local'" json:"storage_type"`
	StoragePath  string         `gorm:"size:500" json:"storage_path"`
	IsTrashed    bool           `gorm:"default:false;index" json:"is_trashed"`
	TrashedAt    *time.Time     `json:"trashed_at"`
	OriginalPath string         `gorm:"size:1000" json:"-"` // set while in trash, enables restore
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `gorm:"index" json:"-"`

	// Relations
	User User `gorm:"foreignKey:UserID" json:"-"`
}

func (f *File) BeforeCreate(*gorm.DB) error {
	generateUUID(&f.ID)

	return nil
}

// CountsAgainstQuota reports whether this row's bytes were added to used_bytes.
//
// Nil is the normal state for a row the application created: the database
// default is true, and the pointer only carries an explicit false for files
// adopted from disk.
func (f *File) CountsAgainstQuota() bool {
	return f.QuotaCharged == nil || *f.QuotaCharged
}

func (File) TableName() string {
	return "files"
}

type ShareLink struct {
	ID           uuid.UUID  `gorm:"type:uuid;primary_key" json:"id"`
	UserID       uuid.UUID  `gorm:"type:uuid;index;not null" json:"user_id"`
	FileID       uuid.UUID  `gorm:"type:uuid;index;not null" json:"file_id"`
	Token        string     `gorm:"uniqueIndex;size:64;not null" json:"token"`
	PasswordHash string     `gorm:"size:255" json:"-"`
	ExpiresAt    *time.Time `gorm:"index" json:"expires_at"`
	MaxViews     int        `gorm:"default:0" json:"max_views"`
	ViewCount    int        `gorm:"default:0" json:"view_count"`
	IsActive     bool       `gorm:"default:true;index" json:"is_active"`
	// Permission is "read" (default) or "write". A "write" share on a
	// folder lets visitors upload into it.
	Permission string `gorm:"size:20;default:'read'" json:"permission"`
	// UploadPolicy narrows who a "write" link accepts files from: "anyone"
	// (the default — anyone holding the link, account or not) or "users"
	// (only signed-in accounts). It is meaningless on a read link and stored
	// as "anyone" there. Empty is read as "anyone" for rows written before the
	// column existed.
	UploadPolicy string         `gorm:"size:20;default:'anyone'" json:"upload_policy"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `gorm:"index" json:"-"`

	// Relations
	User User `gorm:"foreignKey:UserID" json:"-"`
	File File `gorm:"foreignKey:FileID" json:"-"`
	// Items carries the full set when one link covers several files/folders.
	// A single-item share has no rows here and is described entirely by File,
	// which is also the column existing links were created with.
	Items []ShareLinkItem `gorm:"foreignKey:ShareLinkID" json:"-"`
}

func (s *ShareLink) BeforeCreate(*gorm.DB) error {
	generateUUID(&s.ID)
	return nil
}

func (ShareLink) TableName() string {
	return "share_links"
}

// ShareLinkItem is one member of a multi-item share: the link opens a list of
// everything in the set instead of a single file or folder.
type ShareLinkItem struct {
	ID          uuid.UUID `gorm:"type:uuid;primary_key" json:"id"`
	ShareLinkID uuid.UUID `gorm:"type:uuid;index;not null" json:"share_link_id"`
	FileID      uuid.UUID `gorm:"type:uuid;index;not null" json:"file_id"`
	// Position preserves the order the owner selected the items in, which is
	// the order the public page lists them.
	Position  int       `gorm:"not null;default:0" json:"position"`
	CreatedAt time.Time `json:"created_at"`

	File File `gorm:"foreignKey:FileID" json:"-"`
}

func (i *ShareLinkItem) BeforeCreate(*gorm.DB) error {
	generateUUID(&i.ID)
	return nil
}

func (ShareLinkItem) TableName() string {
	return "share_link_items"
}

type Setting struct {
	Key         string    `gorm:"primaryKey;size:100" json:"key"`
	Value       string    `gorm:"type:text" json:"value"`
	Description string    `gorm:"size:500" json:"description"`
	IsPublic    bool      `gorm:"default:false" json:"is_public"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (Setting) TableName() string {
	return "settings"
}

type UploadSession struct {
	ID             uuid.UUID      `gorm:"type:uuid;primary_key" json:"id"`
	UserID         uuid.UUID      `gorm:"type:uuid;index;not null" json:"user_id"`
	FileID         *uuid.UUID     `gorm:"type:uuid;index" json:"file_id"`
	ParentID       *uuid.UUID     `gorm:"type:uuid;index" json:"parent_id"`
	Filename       string         `gorm:"size:255;not null" json:"filename"`
	TargetPath     string         `gorm:"size:1000;not null" json:"target_path"`
	TotalSize      int64          `gorm:"not null" json:"total_size"`
	ChunkSize      int64          `gorm:"not null" json:"chunk_size"`
	TotalChunks    int            `gorm:"not null" json:"total_chunks"`
	UploadedChunks int            `gorm:"default:0" json:"uploaded_chunks"`
	Status         string         `gorm:"size:20;default:'pending'" json:"status"` // pending, uploading, completing, completed, failed, expired
	ErrorMessage   string         `gorm:"size:500" json:"error,omitempty"`
	TempDir        string         `gorm:"size:500" json:"temp_dir"`
	Checksum       string         `gorm:"size:64" json:"checksum"`
	ExpiresAt      time.Time      `gorm:"index" json:"expires_at"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `gorm:"index" json:"-"`
}

func (u *UploadSession) BeforeCreate(*gorm.DB) error {
	generateUUID(&u.ID)
	return nil
}

func (UploadSession) TableName() string {
	return "upload_sessions"
}

// TusUpload is the server-side state of one tus 1.0 upload.
//
// Unlike UploadSession, whose bytes live as one file per chunk and whose state
// is held in memory, a tus upload appends to a single data file and every
// field here has to survive a restart: that is the whole point of speaking tus.
// The row is therefore the source of truth for target path and limits, and the
// data file's size is the source of truth for the offset.
type TusUpload struct {
	ID       uuid.UUID  `gorm:"type:uuid;primary_key" json:"id"`
	UserID   uuid.UUID  `gorm:"type:uuid;index;not null" json:"user_id"`
	FileID   *uuid.UUID `gorm:"type:uuid;index" json:"file_id"`
	ParentID *uuid.UUID `gorm:"type:uuid;index" json:"parent_id"`
	Filename string     `gorm:"size:255;not null" json:"filename"`
	// TargetPath is the final, scoped path the assembled bytes are renamed to.
	TargetPath string `gorm:"size:1000;not null" json:"target_path"`
	TotalSize  int64  `gorm:"not null" json:"total_size"`
	// Offset is what the database believes has been written. The data file's
	// size is checked against it on every HEAD/PATCH, because a crash between
	// the append and this row's update would otherwise leave the two disagreeing
	// forever — and the client would be told to resend bytes already on disk, or
	// worse, skip bytes that never arrived.
	Offset       int64     `gorm:"not null;default:0" json:"offset"`
	Checksum     string    `gorm:"size:64" json:"checksum"`
	Status       string    `gorm:"size:20;default:'uploading'" json:"status"` // uploading, finalizing, completed, failed
	ErrorMessage string    `gorm:"size:500" json:"error,omitempty"`
	ExpiresAt    time.Time `gorm:"index" json:"expires_at"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (t *TusUpload) BeforeCreate(*gorm.DB) error {
	generateUUID(&t.ID)
	return nil
}

func (TusUpload) TableName() string {
	return "tus_uploads"
}

type AuditLog struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key" json:"id"`
	UserID     *uuid.UUID `gorm:"type:uuid;index" json:"user_id"`
	Action     string     `gorm:"size:50;not null;index" json:"action"`
	Resource   string     `gorm:"size:50" json:"resource"`
	ResourceID *uuid.UUID `gorm:"type:uuid;index" json:"resource_id"`
	Details    string     `gorm:"type:text" json:"details"`
	IPAddress  string     `gorm:"size:45" json:"ip_address"`
	UserAgent  string     `gorm:"size:500" json:"user_agent"`
	CreatedAt  time.Time  `gorm:"index" json:"created_at"`
}

func (a *AuditLog) BeforeCreate(*gorm.DB) error {
	generateUUID(&a.ID)
	return nil
}

func (AuditLog) TableName() string {
	return "audit_logs"
}

// DTOs for API
type UserResponse struct {
	ID          uuid.UUID `json:"id"`
	Username    string    `json:"username"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	AvatarURL   string    `json:"avatar_url"`
	Role        string    `json:"role"`
	QuotaBytes  int64     `json:"quota_bytes"`
	UsedBytes   int64     `json:"used_bytes"`
	// HomePath is the user's root directory; "" means the storage root.
	HomePath string `json:"home_path"`
	IsActive bool   `json:"is_active"`
	// MustRotatePassword has to be on the wire, not just in the database.
	//
	// Without it the client cannot tell an account confined to the password
	// change from an account that is broken: every route answers 403, the
	// session is valid, and nothing on screen explains why. The field is what
	// routes the app to the one page that can clear the condition.
	MustRotatePassword bool      `json:"must_rotate_password"`
	CreatedAt          time.Time `json:"created_at"`
}

type FileResponse struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Path       string     `json:"path"`
	Size       int64      `json:"size"`
	MimeType   string     `json:"mime_type"`
	IsDir      bool       `json:"is_dir"`
	IsFavorite bool       `json:"is_favorite"`
	TakenAt    *time.Time `json:"taken_at"`
	Checksum   string     `json:"checksum"`
	ParentID   *uuid.UUID `json:"parent_id"`
	IsTrashed  bool       `json:"is_trashed"`
	TrashedAt  *time.Time `json:"trashed_at"`
	// OriginalPath is only exposed for trashed items, so the client can label
	// where a file will return to on restore.
	OriginalPath string    `json:"original_path,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Missing marks a row whose bytes are gone from storage. Only the photo
	// timeline fills it in; the client uses it to label the tile.
	Missing bool `json:"missing,omitempty"`
}

// FolderNode is a lightweight entry for the move/copy destination picker.
type FolderNode struct {
	ID       uuid.UUID    `json:"id"`
	Name     string       `json:"name"`
	Path     string       `json:"path"`
	ParentID *uuid.UUID   `json:"parent_id"`
	Children []FolderNode `json:"children,omitempty"`
}

// ToFileResponse centralises model -> DTO conversion so every endpoint emits
// the same shape.
func ToFileResponse(f *File) FileResponse {
	return FileResponse{
		ID:           f.ID,
		Name:         f.Name,
		Path:         f.Path,
		Size:         f.Size,
		MimeType:     f.MimeType,
		IsDir:        f.IsDir,
		IsFavorite:   f.IsFavorite,
		TakenAt:      f.TakenAt,
		Checksum:     f.Checksum,
		ParentID:     f.ParentID,
		IsTrashed:    f.IsTrashed,
		TrashedAt:    f.TrashedAt,
		OriginalPath: f.OriginalPath,
		CreatedAt:    f.CreatedAt,
		UpdatedAt:    f.UpdatedAt,
	}
}

type ShareLinkResponse struct {
	ID     uuid.UUID `json:"id"`
	FileID uuid.UUID `json:"file_id"`
	// ItemCount is how many files/folders the link opens. It is 1 for an
	// ordinary single-item share and N for a multi-item one.
	ItemCount  int        `json:"item_count"`
	FileName   string     `json:"file_name"`
	Token      string     `json:"token"`
	URL        string     `json:"url"`
	ExpiresAt  *time.Time `json:"expires_at"`
	MaxViews   int        `json:"max_views"`
	ViewCount  int        `json:"view_count"`
	IsActive   bool       `json:"is_active"`
	Permission string     `json:"permission"`
	// Status is one of share.StatusActive / StatusInactive / StatusExpired /
	// StatusLimitNeeded, so the UI does not re-derive the rules.
	Status      string `json:"status"`
	HasPassword bool   `json:"has_password"`
	// UploadPolicy is reflected back so the owner's dialog can show, and the
	// public page can announce, who may upload through a write link.
	UploadPolicy string    `json:"upload_policy"`
	CreatedAt    time.Time `json:"created_at"`
}

type StorageStats struct {
	TotalFiles   int64 `json:"total_files"`
	TotalFolders int64 `json:"total_folders"`
	TotalSize    int64 `json:"total_size"`
	// TotalQuota is the sum of every user's storage allowance, so the admin
	// view can show a meaningful used/total bar.
	TotalQuota int64 `json:"total_quota"`
	// Disk usage of the storage root (used/free/total bytes), so the admin
	// view can show the real server capacity the way filebrowser does.
	DiskUsed  int64 `json:"disk_used"`
	DiskFree  int64 `json:"disk_free"`
	DiskTotal int64 `json:"disk_total"`
}

type UserStats struct {
	TotalUsers  int64 `json:"total_users"`
	ActiveUsers int64 `json:"active_users"`
	TotalShares int64 `json:"total_shares"`
}
