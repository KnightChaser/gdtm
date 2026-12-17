package drive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
)

const (
	defaultBaseURL       = "https://www.googleapis.com/drive/v3"
	defaultUploadBaseURL = "https://www.googleapis.com/upload/drive/v3"
)

// ErrCrossHostRedirect is returned when a redirect attempts to send credentials to a different host.
var ErrCrossHostRedirect = errors.New("refusing to follow cross-host redirect with credentials")

// Client implements Google Drive REST API v3 metadata and directory operations.
type Client struct {
	BaseURL       string
	UploadBaseURL string
	TokenSource   auth.TokenSource
	HTTPClient    *http.Client
}

// NewClient creates a Drive v3 Client with safe redirect handling.
func NewClient(ts auth.TokenSource) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Keep the standard bounded dial and TLS handshake timeouts.
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &Client{
		BaseURL:       defaultBaseURL,
		UploadBaseURL: defaultUploadBaseURL,
		TokenSource:   ts,
		HTTPClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.Response != nil && req.Response.StatusCode == http.StatusPermanentRedirect {
					return http.ErrUseLastResponse
				}
				if len(via) > 0 && req.URL.Host != via[0].URL.Host {
					return ErrCrossHostRedirect
				}
				if len(via) >= 5 {
					return errors.New("stopped after 5 redirects")
				}
				return nil
			},
		},
	}
}

// EscapeQueryValue escapes backslashes and single quotes for Drive files.list q parameters.
func EscapeQueryValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

// FetchUser implements auth.UserInfoFetcher using Drive's about?fields=user endpoint.
func (c *Client) FetchUser(ctx context.Context, accessToken string) (*auth.Account, error) {
	u := strings.TrimRight(c.BaseURL, "/") + "/about?fields=user(permissionId,emailAddress)"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	var resp struct {
		User struct {
			PermissionID string `json:"permissionId"`
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, err
	}
	return &auth.Account{
		ID:           resp.User.PermissionID,
		DisplayEmail: resp.User.EmailAddress,
	}, nil
}

// GetAboutUser retrieves the authenticated Drive user identity using TokenSource.
func (c *Client) GetAboutUser(ctx context.Context) (*auth.Account, error) {
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	return c.FetchUser(ctx, tok)
}

type driveFileJSON struct {
	Parents        []string `json:"parents"`
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	MimeType       string   `json:"mimeType"`
	Size           string   `json:"size"`
	ModifiedTime   string   `json:"modifiedTime"`
	Version        string   `json:"version"`
	HeadRevisionID string   `json:"headRevisionId"`
	MD5Checksum    string   `json:"md5Checksum"`
	SHA256Checksum string   `json:"sha256Checksum"`
	Trashed        bool     `json:"trashed"`
	Capabilities   struct {
		CanDownload bool `json:"canDownload"`
	} `json:"capabilities"`
}

// ListChildren returns a single page of non-trashed children in parentID.
func (c *Client) ListChildren(ctx context.Context, parentID string, pageToken string) ([]RemoteEntry, string, error) {
	if parentID == "" {
		parentID = "root"
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return nil, "", err
	}

	q := fmt.Sprintf("'%s' in parents and trashed = false", EscapeQueryValue(parentID))
	params := url.Values{}
	params.Set("q", q)
	params.Set("pageSize", "100")
	params.Set("fields", "nextPageToken,files(id,name,mimeType,size,modifiedTime,version,headRevisionId,md5Checksum,sha256Checksum,trashed,capabilities(canDownload))")
	params.Set("orderBy", "folder,name")
	if pageToken != "" {
		params.Set("pageToken", pageToken)
	}

	u := strings.TrimRight(c.BaseURL, "/") + "/files?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	var resp struct {
		NextPageToken string          `json:"nextPageToken"`
		Files         []driveFileJSON `json:"files"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return nil, "", err
	}

	entries := make([]RemoteEntry, 0, len(resp.Files))
	for _, f := range resp.Files {
		entry, err := toRemoteEntry(f)
		if err != nil {
			return nil, "", err
		}
		entries = append(entries, entry)
	}
	return entries, resp.NextPageToken, nil
}

// GetFileMetadata fetches metadata for a single Drive file by ID.
func (c *Client) GetFileMetadata(ctx context.Context, fileID string) (*RemoteEntry, error) {
	if fileID == "" {
		return nil, errors.New("fileID must not be empty")
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("fields", "id,parents,name,mimeType,size,modifiedTime,version,headRevisionId,md5Checksum,sha256Checksum,trashed,capabilities(canDownload)")
	u := strings.TrimRight(c.BaseURL, "/") + "/files/" + url.PathEscape(fileID) + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	var f driveFileJSON
	if err := c.doJSON(req, &f); err != nil {
		return nil, err
	}
	entry, err := toRemoteEntry(f)
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

// CreateFolder creates a new folder under parentID.
func (c *Client) CreateFolder(ctx context.Context, parentID, name string) (*RemoteEntry, error) {
	if name == "" {
		return nil, errors.New("folder name must not be empty")
	}
	if parentID == "" {
		parentID = "root"
	}
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return nil, err
	}

	payload, err := json.Marshal(map[string]any{
		"name":     name,
		"mimeType": FolderMimeType,
		"parents":  []string{parentID},
	})
	if err != nil {
		return nil, err
	}

	u := strings.TrimRight(c.BaseURL, "/") + "/files?fields=id,name,mimeType,modifiedTime,trashed"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")

	var f driveFileJSON
	if err := c.doJSON(req, &f); err != nil {
		return nil, err
	}
	entry, err := toRemoteEntry(f)
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

// GenerateID requests a pre-generated Drive file ID via files.generateIds.
func (c *Client) GenerateID(ctx context.Context) (string, error) {
	tok, err := c.TokenSource.AccessToken(ctx)
	if err != nil {
		return "", err
	}

	u := strings.TrimRight(c.BaseURL, "/") + "/files/generateIds?count=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	var resp struct {
		IDs []string `json:"ids"`
	}
	if err := c.doJSON(req, &resp); err != nil {
		return "", err
	}
	if len(resp.IDs) == 0 || resp.IDs[0] == "" {
		return "", errors.New("drive generateIds returned no IDs")
	}
	return resp.IDs[0], nil
}

func (c *Client) doJSON(req *http.Request, out any) error {
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrCrossHostRedirect) {
			return ErrCrossHostRedirect
		}
		if req.Context().Err() != nil {
			return req.Context().Err()
		}
		return ErrTransient
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return responseError(resp)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read drive response: %w", err)
	}

	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode drive response: %w", err)
		}
	}
	return nil
}

func toRemoteEntry(f driveFileJSON) (RemoteEntry, error) {
	var size int64
	if f.Size != "" {
		parsed, err := strconv.ParseInt(f.Size, 10, 64)
		if err != nil {
			return RemoteEntry{}, fmt.Errorf("invalid file size %q for %s: %w", f.Size, f.ID, err)
		}
		size = parsed
	}
	var modTime time.Time
	if f.ModifiedTime != "" {
		if t, err := time.Parse(time.RFC3339Nano, f.ModifiedTime); err == nil {
			modTime = t.UTC()
		}
	}

	isFolder := f.MimeType == FolderMimeType
	isShortcut := f.MimeType == ShortcutMimeType
	isGoogleNative := !isFolder && !isShortcut && strings.HasPrefix(f.MimeType, GoogleAppsPrefix)

	var unsupportedReason string
	if isShortcut {
		unsupportedReason = "Google Drive shortcuts are not supported for direct transfer"
	} else if isGoogleNative {
		unsupportedReason = "Google-native documents require export and are not supported in MVP"
	}

	return RemoteEntry{
		Parents:           f.Parents,
		SizeMissing:       f.Size == "",
		ID:                f.ID,
		Name:              f.Name,
		MimeType:          f.MimeType,
		Size:              size,
		ModifiedTime:      modTime,
		Version:           f.Version,
		HeadRevisionID:    f.HeadRevisionID,
		MD5Checksum:       f.MD5Checksum,
		SHA256Checksum:    f.SHA256Checksum,
		CanDownload:       f.Capabilities.CanDownload,
		Trashed:           f.Trashed,
		IsFolder:          isFolder,
		IsGoogleNative:    isGoogleNative,
		IsShortcut:        isShortcut,
		UnsupportedReason: unsupportedReason,
	}, nil
}
