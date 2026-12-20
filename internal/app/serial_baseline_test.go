package app

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

type serialFakeDrive struct {
	srv                *httptest.Server
	mu                 sync.Mutex
	nextGenID          int
	stored             map[string][]byte
	parents            map[string]string
	generateIDs        atomic.Int32
	folderMetaCalls    atomic.Int32
	fileMetaCalls      atomic.Int32
	createSessionCalls atomic.Int32
	uploadPUTCalls     atomic.Int32
	downloadMediaCalls atomic.Int32
	inFlight           atomic.Int32
	maxConcurrent      atomic.Int32

	holdFirstUpload    bool
	firstUploadEntered chan struct{}
	releaseFirstUpload chan struct{}
	firstOnce          sync.Once
}

func newSerialFakeDrive(downloadID string, downloadPayload []byte) *serialFakeDrive {
	f := &serialFakeDrive{
		stored:             map[string][]byte{downloadID: downloadPayload},
		parents:            map[string]string{downloadID: "root"},
		holdFirstUpload:    true,
		firstUploadEntered: make(chan struct{}),
		releaseFirstUpload: make(chan struct{}),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files/generateIds":
			f.generateIDs.Add(1)
			f.mu.Lock()
			f.nextGenID++
			id := fmt.Sprintf("gen-%d", f.nextGenID)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ids": []string{id}})

		case r.Method == http.MethodGet && r.URL.Path == "/files/folder":
			f.folderMetaCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"folder","name":"Target","mimeType":"application/vnd.google-apps.folder","trashed":false}`)

		case r.Method == http.MethodPost && r.URL.Path == "/files":
			f.createSessionCalls.Add(1)
			var req struct {
				ID      string   `json:"id"`
				Parents []string `json:"parents"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			parent := "root"
			if len(req.Parents) > 0 && req.Parents[0] != "" {
				parent = req.Parents[0]
			}
			f.mu.Lock()
			f.parents[req.ID] = parent
			f.mu.Unlock()
			w.Header().Set("Location", f.srv.URL+"/upload/"+req.ID)
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/"):
			id := strings.TrimPrefix(r.URL.Path, "/upload/")
			cur := f.inFlight.Add(1)
			for {
				prev := f.maxConcurrent.Load()
				if cur <= prev || f.maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer f.inFlight.Add(-1)

			if f.holdFirstUpload {
				f.firstOnce.Do(func() {
					close(f.firstUploadEntered)
					<-f.releaseFirstUpload
				})
			}
			f.uploadPUTCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.stored[id] = append([]byte(nil), body...)
			parent := f.parents[id]
			f.mu.Unlock()

			sum256 := fmt.Sprintf("%x", sha256.Sum256(body))
			sumMD5 := fmt.Sprintf("%x", md5.Sum(body))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             id,
				"parents":        []string{parent},
				"size":           fmt.Sprintf("%d", len(body)),
				"sha256Checksum": sum256,
				"md5Checksum":    sumMD5,
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/files/")
			if r.URL.Query().Get("alt") == "media" {
				f.downloadMediaCalls.Add(1)
				cur := f.inFlight.Add(1)
				for {
					prev := f.maxConcurrent.Load()
					if cur <= prev || f.maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer f.inFlight.Add(-1)

				f.mu.Lock()
				payload := append([]byte(nil), f.stored[id]...)
				f.mu.Unlock()
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload)
				return
			}
			f.fileMetaCalls.Add(1)
			f.mu.Lock()
			payload := f.stored[id]
			parent := f.parents[id]
			f.mu.Unlock()
			sum256 := fmt.Sprintf("%x", sha256.Sum256(payload))
			sumMD5 := fmt.Sprintf("%x", md5.Sum(payload))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             id,
				"name":           id + ".bin",
				"mimeType":       "application/octet-stream",
				"parents":        []string{parent},
				"size":           fmt.Sprintf("%d", len(payload)),
				"version":        "1",
				"sha256Checksum": sum256,
				"md5Checksum":    sumMD5,
				"capabilities":   map[string]bool{"canDownload": true},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	return f
}

func TestSerialBaselineUploadAndDownloadOrdering(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "baseline.db")
	srcA := filepath.Join(dir, "a.bin")
	srcB := filepath.Join(dir, "b.bin")
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payloadA := []byte("serial-upload-alpha-payload")
	payloadB := []byte("serial-upload-beta-payload")
	payloadC := []byte("serial-download-gamma-payload")
	if err := os.WriteFile(srcA, payloadA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcB, payloadB, 0o600); err != nil {
		t.Fatal(err)
	}

	fake := newSerialFakeDrive("dl-gamma", payloadC)
	defer fake.srv.Close()

	a := NewApp()
	a.ctx = ctx
	a.protector = testSecrets{}
	var (
		mu             sync.Mutex
		completedOrder []string
		seenStates     = make(map[string]map[string]bool)
	)
	a.emit = func(_ context.Context, name string, args ...any) {
		if name != "transfer:snapshot" || len(args) == 0 {
			return
		}
		ev, ok := args[0].(transferEvent)
		if !ok || ev.Job == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if seenStates[ev.Job.ID] == nil {
			seenStates[ev.Job.ID] = make(map[string]bool)
		}
		seenStates[ev.Job.ID][ev.Job.State] = true
		if ev.Job.State == string(transfer.StateCompleted) {
			completedOrder = append(completedOrder, ev.Job.ID)
		}
	}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)
	serialPrefs := a.GetPreferences()
	serialPrefs.MaxConcurrentFiles = 1
	if err := a.SavePreferences(serialPrefs); err != nil {
		t.Fatalf("SavePreferences(serial) = %v", err)
	}

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	if err := a.store.SaveSecret(ctx, "oauth_account", acctJSON); err != nil {
		t.Fatalf("SaveSecret(oauth_account) = %v", err)
	}
	if err := a.store.SaveSecret(ctx, "oauth_token", tokJSON); err != nil {
		t.Fatalf("SaveSecret(oauth_token) = %v", err)
	}
	a.driveCli.BaseURL = fake.srv.URL
	a.driveCli.UploadBaseURL = fake.srv.URL

	jobA, err := a.EnqueueUpload(srcA, "root")
	if err != nil {
		t.Fatalf("EnqueueUpload(A) = %v", err)
	}

	select {
	case <-fake.firstUploadEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first upload PUT barrier")
	}

	jobB, err := a.EnqueueUpload(srcB, "folder")
	if err != nil {
		t.Fatalf("EnqueueUpload(B) = %v", err)
	}
	jobC, err := a.EnqueueDownload("dl-gamma", dlDir)
	if err != nil {
		t.Fatalf("EnqueueDownload(C) = %v", err)
	}

	// While jobA is held in-flight, jobB and jobC must remain Queued with no concurrent network work.
	if fake.createSessionCalls.Load() != 1 {
		t.Fatalf("createSessionCalls while A held = %d, want 1", fake.createSessionCalls.Load())
	}
	if fake.downloadMediaCalls.Load() != 0 {
		t.Fatalf("downloadMediaCalls while A held = %d, want 0", fake.downloadMediaCalls.Load())
	}

	close(fake.releaseFirstUpload)

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		doneCount := len(completedOrder)
		mu.Unlock()
		if doneCount == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for 3 completions; got %d", doneCount)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if got := fake.maxConcurrent.Load(); got != 1 {
		t.Fatalf("maxConcurrent = %d, want 1", got)
	}
	mu.Lock()
	gotOrder := append([]string(nil), completedOrder...)
	mu.Unlock()
	wantOrder := []string{jobA.ID, jobB.ID, jobC.ID}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("completedOrder = %v, want %v", gotOrder, wantOrder)
		}
	}

	if fake.generateIDs.Load() != 2 || fake.createSessionCalls.Load() != 2 || fake.uploadPUTCalls.Load() != 2 || fake.downloadMediaCalls.Load() != 1 {
		t.Fatalf("unexpected API counts: gen=%d create=%d put=%d dl=%d",
			fake.generateIDs.Load(), fake.createSessionCalls.Load(), fake.uploadPUTCalls.Load(), fake.downloadMediaCalls.Load())
	}
	if fake.folderMetaCalls.Load() < 1 {
		t.Fatalf("expected non-root folder validation call, got %d", fake.folderMetaCalls.Load())
	}

	for _, id := range wantOrder {
		j, err := a.store.GetJob(ctx, transfer.JobID(id))
		if err != nil {
			t.Fatalf("GetJob(%s) = %v", id, err)
		}
		if j.State != transfer.StateCompleted || j.ConfirmedOffset != j.TotalBytes || j.VerificationResult != "matched" {
			t.Fatalf("job %s = (%s, %d/%d, %s), want Completed/matched", id, j.State, j.ConfirmedOffset, j.TotalBytes, j.VerificationResult)
		}
	}

	gotDL, err := os.ReadFile(filepath.Join(dlDir, "dl-gamma.bin"))
	if err != nil || string(gotDL) != string(payloadC) {
		t.Fatalf("downloaded bytes = (%q, %v), want %q", gotDL, err, payloadC)
	}
	_ = checkpoint.ErrNotFound
	_ = drive.FolderMimeType
}

func TestSerialBaselineV130PreferencesFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "preferences_v1_3_0.json"))
	if err != nil {
		t.Fatalf("ReadFile(fixture) = %v", err)
	}
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "prefs_v130.db")

	store, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() = %v", err)
	}
	if err := store.SetPreference(ctx, prefKeyUI, string(raw)); err != nil {
		t.Fatalf("SetPreference() = %v", err)
	}
	_ = store.Close()

	a := NewApp()
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	got := a.GetPreferences()
	if got.UnitSystem != metrics.UnitIEC || got.SizeUnit != metrics.SizeMiB || got.BatchDownloadConflictPolicy != "skip" || !got.NotifyOnQueueComplete || !got.PlaySoundOnQueueComplete || got.Theme != "dark" {
		t.Fatalf("reloaded v1.3.0 preferences = %+v", got)
	}
	if got.MaxConcurrentFiles != metrics.DefaultMaxConcurrentFiles ||
		got.ParallelFileMaxMiB != metrics.DefaultParallelFileMaxMiB ||
		got.MaxRequestRetries != metrics.DefaultMaxRequestRetries ||
		got.RetryBaseSeconds != metrics.DefaultRetryBaseSeconds ||
		got.RetryCapSeconds != metrics.DefaultRetryCapSeconds {
		t.Fatalf("v1.3.0 fixture did not inherit v1.4.0 defaults: %+v", got)
	}
}
