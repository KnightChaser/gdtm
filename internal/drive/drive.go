// Package drive provides Google Drive REST API v3 metadata and transfer adapters.
package drive

import (
	"context"
	"io"
	"time"
)

const (
	// FolderMimeType is the Google Drive MIME type for folders.
	FolderMimeType = "application/vnd.google-apps.folder"
	// ShortcutMimeType is the Google Drive MIME type for shortcuts.
	ShortcutMimeType = "application/vnd.google-apps.shortcut"
	// GoogleAppsPrefix identifies Google-native documents (Docs, Sheets, Slides, etc.).
	GoogleAppsPrefix = "application/vnd.google-apps."
)

// RemoteEntry represents a file or folder in Google Drive.
type RemoteEntry struct {
	Parents           []string  `json:"parents,omitempty"`
	SizeMissing       bool      `json:"-"`
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	MimeType          string    `json:"mimeType"`
	Size              int64     `json:"size"`
	ModifiedTime      time.Time `json:"modifiedTime"`
	Version           string    `json:"version,omitempty"`
	HeadRevisionID    string    `json:"headRevisionId,omitempty"`
	MD5Checksum       string    `json:"md5Checksum,omitempty"`
	SHA256Checksum    string    `json:"sha256Checksum,omitempty"`
	CanDownload       bool      `json:"canDownload"`
	Trashed           bool      `json:"trashed"`
	IsFolder          bool      `json:"isFolder"`
	IsGoogleNative    bool      `json:"isGoogleNative"`
	IsShortcut        bool      `json:"isShortcut"`
	HasThumbnail      bool      `json:"hasThumbnail,omitempty"`
	ThumbnailLink     string    `json:"-"`
	UnsupportedReason string    `json:"unsupportedReason,omitempty"`
}

// MetadataClient browses My Drive folders, creates folders, and generates pre-allocated file IDs.
type MetadataClient interface {
	ListChildren(ctx context.Context, parentID string, pageToken string) ([]RemoteEntry, string, error)
	GetFileMetadata(ctx context.Context, fileID string) (*RemoteEntry, error)
	CreateFolder(ctx context.Context, parentID, name string) (*RemoteEntry, error)
	GenerateID(ctx context.Context) (string, error)
}

// TransferClient executes resumable uploads and byte-range downloads (implemented in T04/T05).
type TransferClient interface {
	UploadChunk(ctx context.Context, sessionURI string, r io.Reader, offset, length, total int64) (int64, bool, error)
	DownloadRange(ctx context.Context, fileID string, start, end int64, w io.Writer) (int64, error)
}
