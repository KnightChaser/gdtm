package drive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

var (
	// ErrSessionExpired is returned when Drive responds 404 or 410 for a resumable upload session.
	ErrSessionExpired = errors.New("upload session expired or not found")
	// ErrAlreadyExists is returned when Drive responds 409 Conflict for a pre-generated file ID.
	ErrAlreadyExists = errors.New("drive file ID already exists")
	// ErrInvalidRange is returned when a Drive Range header is malformed or out of bounds.
	ErrInvalidRange = errors.New("invalid drive range header")
)

// InitUploadRequest describes the metadata for initiating a resumable upload or zero-byte create.
type InitUploadRequest struct {
	FileID        string
	Name          string
	ParentID      string
	MimeType      string
	TotalBytes    int64
	AppProperties map[string]string
}

// ChunkResult describes the outcome of a resumable upload PUT or session probe.
type ChunkResult struct {
	Completed      bool
	ConfirmedBytes int64
	Entry          *RemoteEntry
}

// ParseRangeHeader parses a Drive 308 Range header (e.g. "bytes=0-1048575") into the next offset.
// An empty header means 0 bytes acknowledged.
func ParseRangeHeader(hdr string, total int64) (int64, error) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return 0, nil
	}
	const prefix = "bytes="
	if !strings.HasPrefix(hdr, prefix) {
		return 0, ErrInvalidRange
	}
	parts := strings.SplitN(strings.TrimPrefix(hdr, prefix), "-", 2)
	if len(parts) != 2 || strings.Contains(hdr, "+") {
		return 0, ErrInvalidRange
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start != 0 {
		return 0, ErrInvalidRange
	}
	last, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || last < 0 || last == math.MaxInt64 || (total > 0 && last >= total) {
		return 0, ErrInvalidRange
	}
	return last + 1, nil
}

// InitiateResumableUpload starts a Drive resumable upload session and returns the Location URI.
func (c *Client) InitiateResumableUpload(ctx context.Context, req InitUploadRequest) (string, error) {
	if req.FileID == "" || req.Name == "" {
		return "", errors.New("fileID and name are required")
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return "", err
	}

	mimeType := req.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	meta := map[string]any{
		"id":       req.FileID,
		"name":     req.Name,
		"mimeType": mimeType,
	}
	if req.ParentID != "" {
		meta["parents"] = []string{req.ParentID}
	}
	if len(req.AppProperties) > 0 {
		meta["appProperties"] = req.AppProperties
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}

	base := c.UploadBaseURL
	if base == "" {
		base = defaultUploadBaseURL
	}
	u := strings.TrimRight(base, "/") + "/files?uploadType=resumable&fields=id,parents,size,md5Checksum,sha256Checksum,trashed"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Content-Type", "application/json; charset=UTF-8")
	httpReq.Header.Set("X-Upload-Content-Type", mimeType)
	httpReq.Header.Set("X-Upload-Content-Length", strconv.FormatInt(req.TotalBytes, 10))

	if err := c.admitRequest(ctx, "initiate_upload", 3); err != nil {
		return "", err
	}
	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return "", ErrTransient
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusConflict {
		return "", ErrAlreadyExists
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", responseError(resp)
	}

	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", errors.New("drive initiate upload response missing Location header")
	}
	return loc, nil
}

// CreateZeroByteFile creates an empty binary file using the pre-generated ID without sending chunks.
func (c *Client) CreateZeroByteFile(ctx context.Context, req InitUploadRequest) (*RemoteEntry, error) {
	if req.FileID == "" || req.Name == "" {
		return nil, errors.New("fileID and name are required")
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return nil, err
	}

	mimeType := req.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	meta := map[string]any{
		"id":       req.FileID,
		"name":     req.Name,
		"mimeType": mimeType,
	}
	if req.ParentID != "" {
		meta["parents"] = []string{req.ParentID}
	}
	if len(req.AppProperties) > 0 {
		meta["appProperties"] = req.AppProperties
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	u := strings.TrimRight(c.BaseURL, "/") + "/files?fields=id,parents,name,mimeType,size,modifiedTime,version,headRevisionId,md5Checksum,sha256Checksum,trashed,capabilities(canDownload)"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Content-Type", "application/json; charset=UTF-8")

	var f driveFileJSON
	if err := c.doJSON(httpReq, &f); err != nil {
		return nil, err
	}
	entry, err := toRemoteEntry(f)
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

// UploadChunk sends a single byte range [offset, offset+length-1] to sessionURI.
func (c *Client) UploadChunk(ctx context.Context, sessionURI string, r io.Reader, offset, length, total int64) (ChunkResult, error) {
	if sessionURI == "" {
		return ChunkResult{}, errors.New("sessionURI must not be empty")
	}
	if length <= 0 || offset < 0 || total <= 0 || offset > total-length {
		return ChunkResult{}, fmt.Errorf("invalid chunk bounds: offset=%d length=%d total=%d", offset, length, total)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, r)
	if err != nil {
		return ChunkResult{}, ErrRejected
	}
	httpReq.ContentLength = length
	httpReq.Header.Set("Content-Length", strconv.FormatInt(length, 10))
	httpReq.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, total))

	return c.doUploadPUT(httpReq, total, offset+length)
}

// ProbeUploadSession queries the server's authoritative confirmed byte offset for sessionURI.
func (c *Client) ProbeUploadSession(ctx context.Context, sessionURI string, total int64) (ChunkResult, error) {
	if sessionURI == "" {
		return ChunkResult{}, errors.New("sessionURI must not be empty")
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, http.NoBody)
	if err != nil {
		return ChunkResult{}, ErrRejected
	}
	httpReq.ContentLength = 0
	httpReq.Header.Set("Content-Length", "0")
	httpReq.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", total))

	return c.doUploadPUT(httpReq, total, total)
}

func (c *Client) doUploadPUT(req *http.Request, total, limit int64) (ChunkResult, error) {
	base, err := url.Parse(c.UploadBaseURL)
	if err == nil && base.Host != "" && req.URL.Host == base.Host && req.URL.Scheme == base.Scheme {
		token, err := c.TokenSource.AccessToken(req.Context())
		if err != nil {
			return ChunkResult{}, ErrUnauthorized
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.payload(req)
	if err != nil {
		return ChunkResult{}, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPermanentRedirect: // 308 Resume Incomplete
		confirmed, err := ParseRangeHeader(resp.Header.Get("Range"), total)
		if err != nil || confirmed > limit || len(resp.Header.Values("Range")) > 1 {
			return ChunkResult{}, ErrInvalidRange
		}
		return ChunkResult{
			Completed:      false,
			ConfirmedBytes: confirmed,
		}, nil
	case http.StatusOK, http.StatusCreated:
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return ChunkResult{}, ErrTransient
		}
		var f driveFileJSON
		if len(bytes.TrimSpace(body)) > 0 {
			if err := json.Unmarshal(body, &f); err != nil {
				return ChunkResult{}, ErrTransient
			}
		}
		entry, err := toRemoteEntry(f)
		if err != nil {
			return ChunkResult{}, ErrTransient
		}
		return ChunkResult{
			Completed:      true,
			ConfirmedBytes: total,
			Entry:          &entry,
		}, nil
	case http.StatusNotFound, http.StatusGone:
		return ChunkResult{}, ErrSessionExpired
	default:
		return ChunkResult{}, responseError(resp)
	}
}

// AbortUploadSession sends DELETE to a resumable upload session URI to discard incomplete remote chunks.
// Google Drive responds with 499 (Client Closed Request), 200, 204, 404, or 410 when aborted/gone.
func (c *Client) AbortUploadSession(ctx context.Context, sessionURI string) error {
	if sessionURI == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, sessionURI, http.NoBody)
	if err != nil {
		return ErrRejected
	}
	req.ContentLength = 0
	req.Header.Set("Content-Length", "0")

	resp, err := c.payload(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound, http.StatusGone, 499:
		return nil
	default:
		return responseError(resp)
	}
}
