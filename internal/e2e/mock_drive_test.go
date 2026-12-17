package e2e

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type mockFile struct {
	ID             string
	Name           string
	ParentID       string
	MimeType       string
	Size           int64
	Version        string
	Data           []byte // nil when bounded sink is used
	SHA256Checksum string
	MD5Checksum    string
	CanDownload    bool
	OmitChecksums  bool
}

type mockSession struct {
	ID          string
	FileID      string
	Name        string
	ParentID    string
	MimeType    string
	TotalBytes  int64
	Confirmed   int64
	BoundedSink bool
	Buf         []byte
	SHA256      hash.Hash
	MD5         hash.Hash
	Expired     bool
	Committed   bool
	SentOffsets []int64
	ProbeCount  int
}

type mockDriveServer struct {
	srv *httptest.Server

	mu       sync.Mutex
	nextID   int64
	files    map[string]*mockFile
	sessions map[string]*mockSession

	// Fault injection hooks / counters
	BoundedSink          bool
	OmitChecksums        bool
	CutAfterUploads      int32 // Drop all data PUTs starting at this 1-based index until cleared
	uploadPUTCount       int32
	DropFinal200         bool
	MalformedRange308    bool
	MalformedDownload206 bool
	ForceDownload200     bool
	ShortDownloadBody    bool
	FailNextPUTStatus    int
	FailNextPUTCount     int
	RevokeToken          bool
	GenerateIDCalls      int32
}

func newMockDriveServer() *mockDriveServer {
	m := &mockDriveServer{
		files:    make(map[string]*mockFile),
		sessions: make(map[string]*mockSession),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/drive/v3/about", m.handleAbout)
	mux.HandleFunc("/drive/v3/files/generateIds", m.handleGenerateIDs)
	mux.HandleFunc("/drive/v3/files", m.handleFiles)
	mux.HandleFunc("/drive/v3/files/", m.handleFileByID)
	mux.HandleFunc("/upload/drive/v3/files", m.handleUploadInit)
	mux.HandleFunc("/upload/session/", m.handleUploadSession)
	m.srv = httptest.NewServer(mux)
	return m
}

func (m *mockDriveServer) Close() { m.srv.Close() }
func (m *mockDriveServer) BaseURL() string {
	return m.srv.URL + "/drive/v3"
}
func (m *mockDriveServer) UploadBaseURL() string {
	return m.srv.URL + "/upload/drive/v3"
}

func (m *mockDriveServer) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	m.mu.Lock()
	revoked := m.RevokeToken
	m.mu.Unlock()
	if revoked {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusUnauthorized)
		return false
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func (m *mockDriveServer) handleAbout(w http.ResponseWriter, r *http.Request) {
	if !m.checkAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"user": map[string]any{
			"permissionId": "perm-e2e-1",
			"emailAddress": "e2e@example.com",
		},
	})
}

func (m *mockDriveServer) handleGenerateIDs(w http.ResponseWriter, r *http.Request) {
	if !m.checkAuth(w, r) {
		return
	}
	atomic.AddInt32(&m.GenerateIDCalls, 1)
	id := atomic.AddInt64(&m.nextID, 1)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ids": []string{fmt.Sprintf("drv-file-%d", id)},
	})
}

func (m *mockDriveServer) handleFiles(w http.ResponseWriter, r *http.Request) {
	if !m.checkAuth(w, r) {
		return
	}
	if r.Method == http.MethodPost {
		var meta struct {
			ID       string   `json:"id"`
			Name     string   `json:"name"`
			MimeType string   `json:"mimeType"`
			Parents  []string `json:"parents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		if _, exists := m.files[meta.ID]; exists {
			m.mu.Unlock()
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		parent := "root"
		if len(meta.Parents) > 0 {
			parent = meta.Parents[0]
		}
		f := &mockFile{
			ID:             meta.ID,
			Name:           meta.Name,
			ParentID:       parent,
			MimeType:       meta.MimeType,
			Size:           0,
			Version:        "1",
			SHA256Checksum: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			MD5Checksum:    "d41d8cd98f00b204e9800998ecf8427e",
			CanDownload:    true,
			OmitChecksums:  m.OmitChecksums,
		}
		m.files[f.ID] = f
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.toJSON())
		return
	}

	m.mu.Lock()
	var list []map[string]any
	for _, f := range m.files {
		list = append(list, f.toJSON())
	}
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"files": list})
}

func (m *mockDriveServer) handleFileByID(w http.ResponseWriter, r *http.Request) {
	if !m.checkAuth(w, r) {
		return
	}
	fileID := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
	m.mu.Lock()
	f, ok := m.files[fileID]
	malformed206 := m.MalformedDownload206
	force200 := m.ForceDownload200
	shortBody := m.ShortDownloadBody
	m.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}

	if r.URL.Query().Get("alt") != "media" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.toJSON())
		return
	}

	rangeHdr := r.Header.Get("Range")
	if !strings.HasPrefix(rangeHdr, "bytes=") {
		http.Error(w, "missing range", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(rangeHdr, "bytes="), "-", 2)
	start, err1 := strconv.ParseInt(parts[0], 10, 64)
	end, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || start < 0 || start >= f.Size {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end >= f.Size {
		end = f.Size - 1
	}

	if force200 {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(f.Data)
		return
	}
	if malformed206 {
		w.Header().Set("Content-Range", "bytes 999999-999999/1")
		w.WriteHeader(http.StatusPartialContent)
		return
	}

	slice := f.Data[start : end+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, f.Size))
	w.WriteHeader(http.StatusPartialContent)
	if shortBody && len(slice) > 1 {
		_, _ = w.Write(slice[:len(slice)-1])
		return
	}
	_, _ = w.Write(slice)
}

func (m *mockDriveServer) handleUploadInit(w http.ResponseWriter, r *http.Request) {
	if !m.checkAuth(w, r) {
		return
	}
	var meta struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		MimeType string   `json:"mimeType"`
		Parents  []string `json:"parents"`
	}
	if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	total, err := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
	if err != nil || total < 0 {
		http.Error(w, "invalid content length", http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	if _, exists := m.files[meta.ID]; exists {
		m.mu.Unlock()
		http.Error(w, "conflict", http.StatusConflict)
		return
	}
	sessID := fmt.Sprintf("sess-%d", atomic.AddInt64(&m.nextID, 1))
	parent := "root"
	if len(meta.Parents) > 0 {
		parent = meta.Parents[0]
	}
	s := &mockSession{
		ID:          sessID,
		FileID:      meta.ID,
		Name:        meta.Name,
		ParentID:    parent,
		MimeType:    meta.MimeType,
		TotalBytes:  total,
		BoundedSink: m.BoundedSink,
		SHA256:      sha256.New(),
		MD5:         md5.New(),
	}
	if !m.BoundedSink {
		s.Buf = make([]byte, 0, total)
	}
	m.sessions[sessID] = s
	m.mu.Unlock()

	w.Header().Set("Location", m.srv.URL+"/upload/session/"+sessID)
	w.WriteHeader(http.StatusOK)
}

func (m *mockDriveServer) handleUploadSession(w http.ResponseWriter, r *http.Request) {
	sessID := strings.TrimPrefix(r.URL.Path, "/upload/session/")

	m.mu.Lock()
	s, ok := m.sessions[sessID]
	failStatus := m.FailNextPUTStatus
	if m.FailNextPUTCount > 0 {
		m.FailNextPUTCount--
	} else {
		failStatus = 0
	}
	cutAt := atomic.LoadInt32(&m.CutAfterUploads)
	dropFinal := m.DropFinal200
	malformed308 := m.MalformedRange308
	omitChecksums := m.OmitChecksums
	m.mu.Unlock()

	if !ok || s.Expired {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if failStatus != 0 {
		if failStatus == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "0")
		}
		w.WriteHeader(failStatus)
		return
	}

	cr := r.Header.Get("Content-Range")
	if strings.HasPrefix(cr, "bytes */") {
		m.mu.Lock()
		s.ProbeCount++
		committed := s.Committed
		confirmed := s.Confirmed
		f := m.files[s.FileID]
		m.mu.Unlock()
		if committed && f != nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.toJSON())
			return
		}
		if confirmed > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", confirmed-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}

	putNum := atomic.AddInt32(&m.uploadPUTCount, 1)
	if cutAt > 0 && putNum >= cutAt {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "cut", http.StatusInternalServerError)
		return
	}

	// Parse "bytes start-end/total"
	rest := strings.TrimPrefix(cr, "bytes ")
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		http.Error(w, "bad content-range", http.StatusBadRequest)
		return
	}
	rangeParts := strings.SplitN(rest[:slash], "-", 2)
	start, err1 := strconv.ParseInt(rangeParts[0], 10, 64)
	end, err2 := strconv.ParseInt(rangeParts[1], 10, 64)
	if err1 != nil || err2 != nil {
		http.Error(w, "bad content-range", http.StatusBadRequest)
		return
	}

	// Stream body without buffering the entire file in memory.
	m.mu.Lock()
	s.SentOffsets = append(s.SentOffsets, start)
	if start != s.Confirmed {
		confirmed := s.Confirmed
		m.mu.Unlock()
		if confirmed > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", confirmed-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	var dst io.Writer = io.MultiWriter(s.SHA256, s.MD5)
	bounded := s.BoundedSink
	m.mu.Unlock()

	expectedLen := end - start + 1
	var chunkBuf []byte
	if !bounded {
		var err error
		chunkBuf, err = io.ReadAll(io.LimitReader(r.Body, expectedLen))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = dst.Write(chunkBuf)
	} else {
		buf := make([]byte, 32*1024)
		written, err := io.CopyBuffer(dst, io.LimitReader(r.Body, expectedLen), buf)
		if err != nil || written != expectedLen {
			http.Error(w, "short chunk", http.StatusBadRequest)
			return
		}
	}

	m.mu.Lock()
	if !bounded {
		s.Buf = append(s.Buf, chunkBuf...)
	}
	s.Confirmed = end + 1
	done := s.Confirmed >= s.TotalBytes
	var created *mockFile
	if done {
		s.Committed = true
		created = &mockFile{
			ID:             s.FileID,
			Name:           s.Name,
			ParentID:       s.ParentID,
			MimeType:       s.MimeType,
			Size:           s.TotalBytes,
			Version:        "1",
			SHA256Checksum: hex.EncodeToString(s.SHA256.Sum(nil)),
			MD5Checksum:    hex.EncodeToString(s.MD5.Sum(nil)),
			CanDownload:    true,
			OmitChecksums:  omitChecksums,
		}
		if !bounded {
			created.Data = s.Buf
		}
		m.files[s.FileID] = created
	}
	confirmed := s.Confirmed
	m.mu.Unlock()

	if done {
		if dropFinal {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "dropped", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(created.toJSON())
		return
	}

	if malformed308 {
		w.Header().Set("Range", "bytes=garbage-range")
	} else {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", confirmed-1))
	}
	w.WriteHeader(http.StatusPermanentRedirect)
}

func (f *mockFile) toJSON() map[string]any {
	out := map[string]any{
		"id":           f.ID,
		"name":         f.Name,
		"mimeType":     f.MimeType,
		"size":         strconv.FormatInt(f.Size, 10),
		"version":      f.Version,
		"trashed":      false,
		"capabilities": map[string]any{"canDownload": f.CanDownload},
	}
	if !f.OmitChecksums {
		out["sha256Checksum"] = f.SHA256Checksum
		out["md5Checksum"] = f.MD5Checksum
	}
	return out
}
