package app

import (
	"time"

	"github.com/KnightChaser/gdtm/internal/drive"
)

// DriveEntry preserves metadata JSON types across the desktop bridge.
type DriveEntry struct {
	Parents           []string `json:"parents,omitempty"`
	SizeMissing       bool     `json:"-"`
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	MimeType          string   `json:"mimeType"`
	Size              int64    `json:"size"`
	ModifiedTime      string   `json:"modifiedTime"`
	Version           string   `json:"version,omitempty"`
	HeadRevisionID    string   `json:"headRevisionId,omitempty"`
	MD5Checksum       string   `json:"md5Checksum,omitempty"`
	SHA256Checksum    string   `json:"sha256Checksum,omitempty"`
	CanDownload       bool     `json:"canDownload"`
	CanAddChildren    *bool    `json:"canAddChildren,omitempty"`
	CanRename         *bool    `json:"canRename,omitempty"`
	CanTrash          *bool    `json:"canTrash,omitempty"`
	Trashed           bool     `json:"trashed"`
	IsFolder          bool     `json:"isFolder"`
	IsGoogleNative    bool     `json:"isGoogleNative"`
	IsShortcut        bool     `json:"isShortcut"`
	HasThumbnail      bool     `json:"hasThumbnail,omitempty"`
	UnsupportedReason string   `json:"unsupportedReason,omitempty"`
}

func driveEntryView(entry drive.RemoteEntry) DriveEntry {
	return DriveEntry{
		Parents:           entry.Parents,
		SizeMissing:       entry.SizeMissing,
		ID:                entry.ID,
		Name:              entry.Name,
		MimeType:          entry.MimeType,
		Size:              entry.Size,
		ModifiedTime:      entry.ModifiedTime.Format(time.RFC3339Nano),
		Version:           entry.Version,
		HeadRevisionID:    entry.HeadRevisionID,
		MD5Checksum:       entry.MD5Checksum,
		SHA256Checksum:    entry.SHA256Checksum,
		CanDownload:       entry.CanDownload,
		CanAddChildren:    entry.CanAddChildren,
		CanRename:         entry.CanRename,
		CanTrash:          entry.CanTrash,
		Trashed:           entry.Trashed,
		IsFolder:          entry.IsFolder,
		IsGoogleNative:    entry.IsGoogleNative,
		IsShortcut:        entry.IsShortcut,
		HasThumbnail:      entry.HasThumbnail,
		UnsupportedReason: entry.UnsupportedReason,
	}
}
