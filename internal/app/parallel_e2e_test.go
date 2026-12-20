package app

import (
	"bytes"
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
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestParallelUploadFaultIsolationAndRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fault_iso.db")

	paths := make([]string, 3)
	for i := 0; i < 3; i++ {
		p := filepath.Join(dir, fmt.Sprintf("f%d.bin", i+1))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("payload-%d", i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	var (
		mu            sync.Mutex
		nextID        int
		stored        = make(map[string][]byte)
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
	)
	entered := make(chan struct{}, 3)
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files/generateIds":
			mu.Lock()
			nextID++
			id := fmt.Sprintf("obj-%d", nextID)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ids": []string{id}})

		case r.Method == http.MethodPost && r.URL.Path == "/files":
			var req struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name == "f2.bin" {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"errors":[{"reason":"insufficientPermissions"}]}}`)
				return
			}
			w.Header().Set("Location", "http://"+r.Host+"/upload/"+req.ID)
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/"):
			id := strings.TrimPrefix(r.URL.Path, "/upload/")
			cur := inFlight.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			inFlight.Add(-1)

			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			stored[id] = append([]byte(nil), body...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             id,
				"parents":        []string{"root"},
				"size":           fmt.Sprintf("%d", len(body)),
				"sha256Checksum": fmt.Sprintf("%x", sha256.Sum256(body)),
				"md5Checksum":    fmt.Sprintf("%x", md5.Sum(body)),
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	prefs := a.GetPreferences()
	prefs.MaxConcurrentFiles = 4
	prefs.ParallelFileMaxMiB = 4
	prefs.MaxRequestRetries = 0
	if err := a.SavePreferences(prefs); err != nil {
		t.Fatalf("SavePreferences() = %v", err)
	}

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)
	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL

	res, err := a.EnqueueUploadBatch(paths, "root")
	if err != nil {
		t.Fatalf("EnqueueUploadBatch() = %v", err)
	}
	if len(res.Jobs) != 3 {
		t.Fatalf("len(Jobs) = %d, want 3", len(res.Jobs))
	}

	// Both f1 and f3 must enter PUT concurrently while f2 fails with 403.
	<-entered
	<-entered
	close(release)

	deadline := time.Now().Add(10 * time.Second)
	for {
		j1, _ := a.store.GetJob(ctx, transfer.JobID(res.Jobs[0].ID))
		j2, _ := a.store.GetJob(ctx, transfer.JobID(res.Jobs[1].ID))
		j3, _ := a.store.GetJob(ctx, transfer.JobID(res.Jobs[2].ID))
		if j1.State == transfer.StateCompleted && j2.State == transfer.StateActionRequired && j3.State == transfer.StateCompleted {
			if j1.VerificationResult != "matched" || j3.VerificationResult != "matched" {
				t.Fatalf("verification results = (%s, %s), want matched", j1.VerificationResult, j3.VerificationResult)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out; states = (%s, %s, %s)", j1.State, j2.State, j3.State)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if maxConcurrent.Load() < 2 {
		t.Fatalf("maxConcurrent = %d, want >= 2", maxConcurrent.Load())
	}
}

func runSyntheticBatchBenchmark(t *testing.T, slots int, fileCount int, rtt time.Duration) (time.Duration, int32, int32) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, fmt.Sprintf("bench_%d.db", slots))
	payload := bytes.Repeat([]byte("A"), 100<<10) // 100 KiB

	paths := make([]string, fileCount)
	for i := 0; i < fileCount; i++ {
		p := filepath.Join(dir, fmt.Sprintf("photo-%03d.jpg", i))
		if err := os.WriteFile(p, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	var (
		mu              sync.Mutex
		nextID          int
		folderMetaCalls atomic.Int32
		inFlight        atomic.Int32
		maxConcurrent   atomic.Int32
	)
	sum256 := fmt.Sprintf("%x", sha256.Sum256(payload))
	sumMD5 := fmt.Sprintf("%x", md5.Sum(payload))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/") {
			cur := inFlight.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
		}
		time.Sleep(rtt)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files/folder":
			folderMetaCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"folder","name":"Photos","mimeType":"application/vnd.google-apps.folder","trashed":false}`)
		case r.Method == http.MethodGet && r.URL.Path == "/files/generateIds":
			mu.Lock()
			nextID++
			id := fmt.Sprintf("b-%d", nextID)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ids": []string{id}})
		case r.Method == http.MethodPost && r.URL.Path == "/files":
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Location", "http://"+r.Host+"/upload/"+req.ID)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/"):
			id := strings.TrimPrefix(r.URL.Path, "/upload/")
			cur := inFlight.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             id,
				"parents":        []string{"folder"},
				"size":           fmt.Sprintf("%d", len(payload)),
				"sha256Checksum": sum256,
				"md5Checksum":    sumMD5,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := NewApp()
	a.ctx = ctx
	a.emit = func(context.Context, string, ...any) {}
	a.protector = testSecrets{}
	if err := a.initWithDBPath(ctx, dbPath); err != nil {
		t.Fatalf("initWithDBPath() = %v", err)
	}
	defer Shutdown(a, ctx)

	prefs := a.GetPreferences()
	prefs.MaxConcurrentFiles = slots
	prefs.ParallelFileMaxMiB = 4
	if err := a.SavePreferences(prefs); err != nil {
		t.Fatalf("SavePreferences() = %v", err)
	}

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)
	a.driveCli.BaseURL = srv.URL
	a.driveCli.UploadBaseURL = srv.URL

	start := time.Now()
	res, err := a.EnqueueUploadBatch(paths, "folder")
	if err != nil {
		t.Fatalf("EnqueueUploadBatch() = %v", err)
	}
	if len(res.Jobs) != fileCount {
		t.Fatalf("len(Jobs) = %d, want %d", len(res.Jobs), fileCount)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		done := 0
		for _, jv := range res.Jobs {
			if j, err := a.store.GetJob(ctx, transfer.JobID(jv.ID)); err == nil && j.State == transfer.StateCompleted {
				done++
			}
		}
		if done == fileCount {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out at %d/%d completed", done, fileCount)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(start), maxConcurrent.Load(), folderMetaCalls.Load()
}

func TestParallelSmallFileThroughputComparison(t *testing.T) {
	const fileCount = 24
	const rtt = 50 * time.Millisecond

	serialDur, serialMax, serialFolderCalls := runSyntheticBatchBenchmark(t, 1, fileCount, rtt)
	parDur, parMax, parFolderCalls := runSyntheticBatchBenchmark(t, 4, fileCount, rtt)

	speedup := float64(serialDur) / float64(parDur)
	t.Logf("24x100KiB @ 50ms RTT: serial=%v (%.2f files/s, maxConc=%d, folderCalls=%d) | 4-slot=%v (%.2f files/s, maxConc=%d, folderCalls=%d) | speedup=%.2fx",
		serialDur, float64(fileCount)/serialDur.Seconds(), serialMax, serialFolderCalls,
		parDur, float64(fileCount)/parDur.Seconds(), parMax, parFolderCalls,
		speedup)

	if serialFolderCalls != 1 || parFolderCalls != 1 {
		t.Fatalf("folderMetaCalls = (%d, %d), want (1, 1)", serialFolderCalls, parFolderCalls)
	}
	if parMax < 2 {
		t.Fatalf("4-slot maxConcurrent = %d, want >= 2", parMax)
	}
	if speedup < 2.0 {
		t.Fatalf("4-slot speedup = %.2fx, want >= 2.00x", speedup)
	}
}
