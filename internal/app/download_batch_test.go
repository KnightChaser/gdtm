package app

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

type batchTestFile struct {
	name        string
	payload     []byte
	statusCode  int
	unsupported bool
}

func newBatchDownloadDriveServer(files map[string]batchTestFile, onMeta func(id string)) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Handle upload ID pre-allocation, resumable session creation & PUT for overlapping upload test.
		if r.Method == http.MethodGet && r.URL.Path == "/files/generateIds" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ids": []string{"up-1"}})
			return
		}
		if r.Method == http.MethodPost && r.URL.Query().Get("uploadType") == "resumable" {
			w.Header().Set("Location", "http://"+r.Host+"/upload-session/up-1")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			sum := sha256.Sum256(body)
			md5Sum := md5.Sum(body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "up-1",
				"name":           "up.bin",
				"parents":        []string{"root"},
				"size":           fmt.Sprintf("%d", len(body)),
				"sha256Checksum": hex.EncodeToString(sum[:]),
				"md5Checksum":    hex.EncodeToString(md5Sum[:]),
			})
			return
		}

		// Extract file ID from /files/<id>
		id := filepath.Base(r.URL.Path)
		f, ok := files[id]
		if !ok {
			http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("alt") == "media" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(f.payload)-1, len(f.payload)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(f.payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(f.payload)
			return
		}
		if onMeta != nil {
			onMeta(id)
		}
		if f.statusCode != 0 && f.statusCode != http.StatusOK {
			http.Error(w, `{"error":{"message":"failed"}}`, f.statusCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if f.unsupported {
			fmt.Fprintf(w, `{"id":%q,"name":%q,"size":"0","mimeType":"application/vnd.google-apps.document"}`, id, f.name)
			return
		}
		sum := sha256.Sum256(f.payload)
		md5Sum := md5.Sum(f.payload)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":             id,
			"name":           f.name,
			"mimeType":       "application/octet-stream",
			"size":           fmt.Sprintf("%d", len(f.payload)),
			"version":        "1",
			"headRevisionId": "rev-1",
			"sha256Checksum": hex.EncodeToString(sum[:]),
			"md5Checksum":    hex.EncodeToString(md5Sum[:]),
			"capabilities":   map[string]any{"canDownload": true},
		})
	}))
}

func assertBatchAccounting(t *testing.T, res BatchDownloadResult, wantSel, wantAdm, wantSkip, wantRej, wantUnatt int) {
	t.Helper()
	if res.Selected != res.Admitted+res.Skipped+res.Rejected+res.Unattempted {
		t.Fatalf("accounting invariant broken: selected=%d != admitted(%d)+skipped(%d)+rejected(%d)+unattempted(%d)",
			res.Selected, res.Admitted, res.Skipped, res.Rejected, res.Unattempted)
	}
	if len(res.Outcomes) != res.Selected {
		t.Fatalf("len(Outcomes)=%d != Selected=%d", len(res.Outcomes), res.Selected)
	}
	if res.Selected != wantSel || res.Admitted != wantAdm || res.Skipped != wantSkip || res.Rejected != wantRej || res.Unattempted != wantUnatt {
		t.Fatalf("batch counts = (sel=%d adm=%d skip=%d rej=%d unatt=%d), want (%d,%d,%d,%d,%d)",
			res.Selected, res.Admitted, res.Skipped, res.Rejected, res.Unattempted,
			wantSel, wantAdm, wantSkip, wantRej, wantUnatt)
	}
}

func TestDownloadBatchDrain(t *testing.T) {
	ctx := context.Background()

	t.Run("FastFirstCompletion_BlockedSecondMetadata_NoEarlyOrDuplicateDrain", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}

		f2MetaEntered := make(chan struct{})
		f2MetaRelease := make(chan struct{})
		var f2Once sync.Once
		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"f1": {name: "first.bin", payload: []byte("first-payload")},
			"f2": {name: "second.bin", payload: []byte("second-payload")},
		}, func(id string) {
			if id == "f2" {
				f2Once.Do(func() {
					close(f2MetaEntered)
					<-f2MetaRelease
				})
			}
		})
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		var drainMu sync.Mutex
		var drains []transfer.QueueDrainSummary
		drainCh := make(chan transfer.QueueDrainSummary, 4)
		a.mu.Lock()
		a.onQueueDrain = func(s transfer.QueueDrainSummary, _ string, _ bool) {
			drainMu.Lock()
			drains = append(drains, s)
			drainMu.Unlock()
			drainCh <- s
		}
		a.mu.Unlock()

		resCh := make(chan BatchDownloadResult, 1)
		errCh := make(chan error, 1)
		go func() {
			r, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
				{RemoteFileID: "f1", Name: "first.bin"},
				{RemoteFileID: "f2", Name: "second.bin"},
			}, destDir, "rename")
			resCh <- r
			errCh <- err
		}()

		select {
		case <-f2MetaEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("f2 metadata was not reached")
		}

		// Wait until f1 has actually finished downloading and committed Completed while f2 is still blocked!
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(destDir, "first.bin")); err == nil {
				jobs, _ := a.ListJobs()
				if len(jobs) == 1 && jobs[0].State == string(transfer.StateCompleted) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		if p := a.manager.ActiveBatchProducers(); p != 1 {
			t.Fatalf("ActiveBatchProducers while f2 blocked = %d, want 1", p)
		}
		drainMu.Lock()
		earlyDrains := len(drains)
		drainMu.Unlock()
		if earlyDrains != 0 {
			t.Fatalf("premature drain fired while f2 metadata was still in flight: %+v", drains)
		}

		// Release f2 and wait for the single coalesced drain.
		close(f2MetaRelease)
		if err := <-errCh; err != nil {
			t.Fatalf("EnqueueDownloadBatch() = %v", err)
		}
		res := <-resCh
		assertBatchAccounting(t, res, 2, 2, 0, 0, 0)
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers on exit = %d, want 0", p)
		}

		select {
		case s := <-drainCh:
			if !s.AllSucceeded() || s.Completed != 2 || s.AdmissionFailed != 0 {
				t.Fatalf("drain summary = %+v, want Completed=2 AllSucceeded=true", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("expected drain notification did not arrive")
		}
		time.Sleep(60 * time.Millisecond)
		drainMu.Lock()
		totalDrains := len(drains)
		drainMu.Unlock()
		if totalDrains != 1 {
			t.Fatalf("total drain notifications = %d, want 1 (no duplicate)", totalDrains)
		}
	})

	t.Run("FailedMiddleItem_PermitsLaterItemsAndSuppressesFalseSuccess", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"ok1":  {name: "one.bin", payload: []byte("1111")},
			"bad2": {name: "doc.gdoc", unsupported: true},
			"ok3":  {name: "three.bin", payload: []byte("3333")},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		rawDrainCh := make(chan transfer.QueueDrainSummary, 4)
		var successNotified atomic.Int32
		a.mu.Lock()
		a.onQueueDrain = func(transfer.QueueDrainSummary, string, bool) {
			successNotified.Add(1)
		}
		a.mu.Unlock()
		a.manager.SetOnQueueDrain(func(s transfer.QueueDrainSummary) {
			rawDrainCh <- s
			a.handleQueueDrain(s)
		})

		res, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "ok1", Name: "one.bin"},
			{RemoteFileID: "bad2", Name: "doc.gdoc"},
			{RemoteFileID: "ok3", Name: "three.bin"},
		}, destDir, "rename")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch() = %v", err)
		}
		assertBatchAccounting(t, res, 3, 2, 0, 1, 0)
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}

		select {
		case s := <-rawDrainCh:
			if s.Completed != 2 || s.AdmissionFailed != 1 || s.AllSucceeded() {
				t.Fatalf("partial batch drain = %+v, want Completed=2 AdmissionFailed=1 AllSucceeded=false", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("drain notification did not arrive")
		}
		if got := successNotified.Load(); got != 0 {
			t.Fatalf("false success notification fired %d times on partial batch", got)
		}
		if _, err := os.Stat(filepath.Join(destDir, "one.bin")); err != nil {
			t.Fatalf("ok1 missing on disk: %v", err)
		}
		if _, err := os.Stat(filepath.Join(destDir, "three.bin")); err != nil {
			t.Fatalf("ok3 missing on disk: %v", err)
		}
	})

	t.Run("DuplicateNames_RenameAutoRenamesAndSkipSkipsDuplicate", func(t *testing.T) {
		dir := t.TempDir()
		renameDir := filepath.Join(dir, "rename")
		skipDir := filepath.Join(dir, "skip")
		_ = os.MkdirAll(renameDir, 0o700)
		_ = os.MkdirAll(skipDir, 0o700)

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"d1": {name: "photo.jpg", payload: []byte("photo-one")},
			"d2": {name: "photo.jpg", payload: []byte("photo-two")},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		drainCh := make(chan transfer.QueueDrainSummary, 4)
		a.mu.Lock()
		a.onQueueDrain = func(s transfer.QueueDrainSummary, _ string, _ bool) { drainCh <- s }
		a.mu.Unlock()

		// 1. Rename policy admits both with distinct target names.
		resRename, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "d1", Name: "photo.jpg"},
			{RemoteFileID: "d2", Name: "photo.jpg"},
		}, renameDir, "rename")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(rename) = %v", err)
		}
		assertBatchAccounting(t, resRename, 2, 2, 0, 0, 0)
		if resRename.Jobs[0].OriginalName == resRename.Jobs[1].OriginalName {
			t.Fatalf("duplicate names not auto-renamed: %q == %q", resRename.Jobs[0].OriginalName, resRename.Jobs[1].OriginalName)
		}
		select {
		case <-drainCh:
		case <-time.After(5 * time.Second):
			t.Fatal("rename batch drain did not arrive")
		}

		// 2. Skip policy admits the first and intentionally skips the duplicate second.
		resSkip, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "d1", Name: "photo.jpg"},
			{RemoteFileID: "d2", Name: "photo.jpg"},
		}, skipDir, "skip")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(skip) = %v", err)
		}
		assertBatchAccounting(t, resSkip, 2, 1, 1, 0, 0)
		if resSkip.Outcomes[1].Status != "skipped" {
			t.Fatalf("duplicate outcome = %+v, want skipped", resSkip.Outcomes[1])
		}
		select {
		case s := <-drainCh:
			if !s.AllSucceeded() || s.Completed != 1 || s.AdmissionFailed != 0 {
				t.Fatalf("skip batch drain = %+v, want Completed=1 AdmissionFailed=0", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("skip batch drain did not arrive")
		}
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
	})

	t.Run("ReplacePolicy_StaleReusedOrMissingApprovalRejectedWithoutOverwrite", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)
		_ = os.WriteFile(filepath.Join(destDir, "a.txt"), []byte("old-a"), 0o600)
		_ = os.WriteFile(filepath.Join(destDir, "b.txt"), []byte("old-b"), 0o600)
		_ = os.WriteFile(filepath.Join(destDir, "c.txt"), []byte("old-c"), 0o600)
		_ = os.WriteFile(filepath.Join(destDir, "d.txt"), []byte("old-d"), 0o600)

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"fa": {name: "a.txt", payload: []byte("new-a")},
			"fb": {name: "b.txt", payload: []byte("new-b")},
			"fc": {name: "c.txt", payload: []byte("new-c")},
			"fd": {name: "d.txt", payload: []byte("new-d")},
			"fe": {name: "e.txt", payload: []byte("new-e")},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		rawDrainCh := make(chan transfer.QueueDrainSummary, 4)
		var successNotified atomic.Int32
		a.mu.Lock()
		a.onQueueDrain = func(transfer.QueueDrainSummary, string, bool) { successNotified.Add(1) }
		a.mu.Unlock()
		a.manager.SetOnQueueDrain(func(s transfer.QueueDrainSummary) {
			rawDrainCh <- s
			a.handleQueueDrain(s)
		})

		cA, err := a.CheckDownloadConflict(destDir, "a.txt")
		if err != nil || !cA.Exists || cA.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict(a.txt) = (%+v, %v)", cA, err)
		}

		res, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "fa", Name: "a.txt", ApprovalToken: cA.ApprovalToken},  // valid single-use token -> admitted
			{RemoteFileID: "fb", Name: "b.txt", ApprovalToken: cA.ApprovalToken},  // reused token -> rejected
			{RemoteFileID: "fc", Name: "c.txt", ApprovalToken: "stale-bogus-tok"}, // stale token -> rejected
			{RemoteFileID: "fd", Name: "d.txt", ApprovalToken: ""},                // missing approval on existing -> rejected
			{RemoteFileID: "fe", Name: "e.txt", ApprovalToken: ""},                // non-existent target -> admitted
		}, destDir, "replace")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(replace) = %v", err)
		}
		assertBatchAccounting(t, res, 5, 2, 0, 3, 0)
		select {
		case s := <-rawDrainCh:
			if s.Completed != 2 || s.AdmissionFailed != 3 || s.AllSucceeded() {
				t.Fatalf("replace partial drain = %+v, want Completed=2 AdmissionFailed=3", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("replace batch drain did not arrive")
		}
		if got := successNotified.Load(); got != 0 {
			t.Fatalf("false success notification fired %d times on partial replace batch", got)
		}

		// Verify a.txt replaced, b/c/d untouched, e.txt created.
		gotA, _ := os.ReadFile(filepath.Join(destDir, "a.txt"))
		gotD, _ := os.ReadFile(filepath.Join(destDir, "d.txt"))
		gotE, _ := os.ReadFile(filepath.Join(destDir, "e.txt"))
		if string(gotA) != "new-a" || string(gotD) != "old-d" || string(gotE) != "new-e" {
			t.Fatalf("disk state mismatch: a=%q d=%q e=%q", gotA, gotD, gotE)
		}
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
	})

	t.Run("AllSkippedAndAllRejected_NeverContaminateLaterGeneration", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)
		_ = os.WriteFile(filepath.Join(destDir, "exists1.bin"), []byte("e1"), 0o600)
		_ = os.WriteFile(filepath.Join(destDir, "exists2.bin"), []byte("e2"), 0o600)

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"e1":   {name: "exists1.bin", payload: []byte("e1")},
			"e2":   {name: "exists2.bin", payload: []byte("e2")},
			"bad1": {name: "b1", unsupported: true},
			"bad2": {name: "b2", unsupported: true},
			"good": {name: "good.bin", payload: []byte("good")},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		drainCh := make(chan transfer.QueueDrainSummary, 4)
		a.mu.Lock()
		a.onQueueDrain = func(s transfer.QueueDrainSummary, _ string, _ bool) { drainCh <- s }
		a.mu.Unlock()

		// 1. All-skipped batch
		rSkip, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "e1", Name: "exists1.bin"},
			{RemoteFileID: "e2", Name: "exists2.bin"},
		}, destDir, "skip")
		if err != nil {
			t.Fatal(err)
		}
		assertBatchAccounting(t, rSkip, 2, 0, 2, 0, 0)

		// 2. All-rejected batch
		rRej, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "bad1", Name: "b1"},
			{RemoteFileID: "bad2", Name: "b2"},
		}, destDir, "rename")
		if err != nil {
			t.Fatal(err)
		}
		assertBatchAccounting(t, rRej, 2, 0, 0, 2, 0)

		select {
		case s := <-drainCh:
			t.Fatalf("unexpected drain after all-skipped/all-rejected batches: %+v", s)
		case <-time.After(60 * time.Millisecond):
		}

		// 3. Subsequent clean batch must report AllSucceeded=true with AdmissionFailed=0!
		rGood, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "good", Name: "good.bin"},
		}, destDir, "rename")
		if err != nil {
			t.Fatal(err)
		}
		assertBatchAccounting(t, rGood, 1, 1, 0, 0, 0)
		select {
		case s := <-drainCh:
			if !s.AllSucceeded() || s.Completed != 1 || s.AdmissionFailed != 0 {
				t.Fatalf("later clean generation contaminated: %+v", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("later clean generation drain did not arrive")
		}
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
	})

	t.Run("AccountChangeMidBatch_StopsAndAccountsForUnattempted", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)

		var f3MetaHits atomic.Int32
		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"f1": {name: "f1.bin", payload: []byte("1")},
			"f2": {name: "f2.bin", payload: []byte("2")},
			"f3": {name: "f3.bin", payload: []byte("3")},
		}, func(id string) {
			if id == "f3" {
				f3MetaHits.Add(1)
			}
		})
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		var switched atomic.Bool
		a.mu.Lock()
		a.onPreflightStep = func(step string) {
			if step == "between_batch_items" && switched.CompareAndSwap(false, true) {
				publishSyntheticAccount(t, a, "principal-B", "tok-B")
			}
		}
		a.mu.Unlock()

		res, err := a.EnqueueDownloadBatch([]BatchDownloadItem{
			{RemoteFileID: "f1", Name: "f1.bin"},
			{RemoteFileID: "f2", Name: "f2.bin"},
			{RemoteFileID: "f3", Name: "f3.bin"},
		}, destDir, "rename")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch() = %v", err)
		}
		assertBatchAccounting(t, res, 3, 1, 0, 1, 1)
		if res.Outcomes[2].Status != "unattempted" {
			t.Fatalf("third outcome = %+v, want unattempted", res.Outcomes[2])
		}
		if got := f3MetaHits.Load(); got != 0 {
			t.Fatalf("f3 metadata requested after account switch = %d, want 0", got)
		}
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && a.manager.HasRunnable() {
			time.Sleep(10 * time.Millisecond)
		}
	})

	t.Run("OverlappingUploadAndDownloadBatches_SingleCoalescedDrain", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)
		upSrc := filepath.Join(dir, "up.bin")
		_ = os.WriteFile(upSrc, []byte("up"), 0o600)

		f2MetaEntered := make(chan struct{})
		f2MetaRelease := make(chan struct{})
		var f2Once sync.Once
		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"d1":   {name: "d1.bin", payload: []byte("d1")},
			"d2":   {name: "d2.bin", payload: []byte("d2")},
			"up-1": {name: "up.bin", payload: []byte("up")},
		}, func(id string) {
			if id == "d2" {
				f2Once.Do(func() {
					close(f2MetaEntered)
					<-f2MetaRelease
				})
			}
		})
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.driveCli.UploadBaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		drainCh := make(chan transfer.QueueDrainSummary, 4)
		a.mu.Lock()
		a.onQueueDrain = func(s transfer.QueueDrainSummary, _ string, _ bool) { drainCh <- s }
		a.mu.Unlock()

		dlDone := make(chan BatchDownloadResult, 1)
		go func() {
			r, _ := a.EnqueueDownloadBatch([]BatchDownloadItem{
				{RemoteFileID: "d1", Name: "d1.bin"},
				{RemoteFileID: "d2", Name: "d2.bin"},
			}, destDir, "rename")
			dlDone <- r
		}()
		<-f2MetaEntered

		// Overlap an upload batch while the download batch producer is open.
		upRes, err := a.EnqueueUploadBatch([]string{upSrc}, "root")
		if err != nil || len(upRes.Jobs) != 1 {
			t.Fatalf("overlapping EnqueueUploadBatch = (%+v, %v)", upRes, err)
		}

		// Neither batch may trigger an early drain while d2 is still blocked.
		select {
		case s := <-drainCh:
			t.Fatalf("premature drain while download batch producer open: %+v", s)
		case <-time.After(80 * time.Millisecond):
		}

		close(f2MetaRelease)
		res := <-dlDone
		assertBatchAccounting(t, res, 2, 2, 0, 0, 0)

		select {
		case s := <-drainCh:
			if !s.AllSucceeded() || s.Completed != 3 || s.AdmissionFailed != 0 {
				t.Fatalf("overlapping drain = %+v, want Completed=3 AllSucceeded=true", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("coalesced drain did not arrive")
		}
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
	})
}
