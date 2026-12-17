// Package drive provides Google Drive REST API v3 metadata and transfer adapters.
//
// Stub for T01; implementation deferred to T03-T05.
package drive

import (
	"context"
	"io"
)

// RemoteEntry represents a file or folder in Google Drive.
type RemoteEntry struct {
	ID       string
	Name     string
	MimeType string
	Size     int64
	IsFolder bool
}

// MetadataClient browses My Drive folders and generates pre-allocated file IDs.
type MetadataClient interface {
	ListChildren(ctx context.Context, parentID string, pageToken string) ([]RemoteEntry, string, error)
	GenerateID(ctx context.Context) (string, error)
}

// TransferClient executes resumable uploads and byte-range downloads.
type TransferClient interface {
	UploadChunk(ctx context.Context, sessionURI string, r io.Reader, offset, length, total int64) (int64, bool, error)
	DownloadRange(ctx context.Context, fileID string, start, end int64, w io.Writer) (int64, error)
}
