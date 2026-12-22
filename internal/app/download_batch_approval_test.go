package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestDownloadBatchApprovalCapacity(t *testing.T) {
	ctx := context.Background()

	runConflictCapacity := func(t *testing.T, count int) {
		t.Helper()
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}
		unrelated := filepath.Join(destDir, "unrelated.keep")
		if err := os.WriteFile(unrelated, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}

		files := make(map[string]batchTestFile, count)
		items := make([]BatchDownloadItem, count)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("f-%04d", i)
			name := fmt.Sprintf("conflict-%04d.bin", i)
			if err := os.WriteFile(filepath.Join(destDir, name), []byte(fmt.Sprintf("old-%04d", i)), 0o600); err != nil {
				t.Fatal(err)
			}
			files[id] = batchTestFile{name: name, payload: []byte(fmt.Sprintf("new-%04d", i))}
			items[i] = BatchDownloadItem{RemoteFileID: id, Name: name}
		}

		srv := newBatchDownloadDriveServer(files, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		// For 1,400 items, pause execution with a lightweight runner so we focus strictly on
		// admission, approval capacity, one-time consumption, and zero leaked state without
		// spending minutes doing 1,400 NTFS replace cycles under -race.
		if count > 260 {
			a.manager.Shutdown()
			a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(rctx context.Context, j *transfer.Job, _ func(int64)) error {
				return a.store.UpdateJobState(context.Background(), j.ID, transfer.StateCompleted, "", "")
			}, nil)
			a.manager.SetOnTerminal(a.handleJobTerminal)
			a.manager.SetOnQueueDrain(a.handleQueueDrain)
		}
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		prep, err := a.PrepareDownloadBatchReplace(items, destDir)
		if err != nil {
			t.Fatalf("PrepareDownloadBatchReplace(%d) = %v", count, err)
		}
		if prep.BatchID == "" || len(prep.Items) != count {
			t.Fatalf("prep = (batchID=%q, len=%d), want non-empty and %d", prep.BatchID, len(prep.Items), count)
		}
		for i, it := range prep.Items {
			if it.ApprovalToken == "" || it.BatchID != prep.BatchID {
				t.Fatalf("prep item %d missing token or batchID: %+v", i, it)
			}
		}

		res, err := a.EnqueueDownloadBatch(prep.Items, destDir, "replace")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(%d) = %v", count, err)
		}
		assertBatchAccounting(t, res, count, count, 0, 0, 0)
		if p := a.manager.ActiveBatchProducers(); p != 0 {
			t.Fatalf("ActiveBatchProducers = %d, want 0", p)
		}
		singleCnt, scopeCnt, tokCnt := a.pendingApprovalCounts()
		if singleCnt != 0 || scopeCnt != 0 || tokCnt != 0 {
			t.Fatalf("leaked pending approvals after batch(%d): single=%d scopes=%d tokens=%d", count, singleCnt, scopeCnt, tokCnt)
		}

		// Replaying any consumed token must be rejected.
		replayRes, err := a.EnqueueDownloadBatch([]BatchDownloadItem{prep.Items[0]}, destDir, "replace")
		if err != nil {
			t.Fatalf("replay EnqueueDownloadBatch() = %v", err)
		}
		assertBatchAccounting(t, replayRes, 1, 0, 0, 1, 0)

		// Wait for workers to settle before verifying unrelated file and shutdown.
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) && a.manager.HasRunnable() {
			time.Sleep(15 * time.Millisecond)
		}
		gotUnrelated, err := os.ReadFile(unrelated)
		if err != nil || string(gotUnrelated) != "keep-me" {
			t.Fatalf("unrelated file altered: (%q, %v)", gotUnrelated, err)
		}
	}

	for _, n := range []int{255, 256, 257, 1400} {
		n := n
		t.Run(fmt.Sprintf("EligibleConflicts_%d", n), func(t *testing.T) {
			runConflictCapacity(t, n)
		})
	}

	t.Run("MixedBatch_SwappedTargetRejected_OnlySwappedFails_NoFalseSuccess", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)

		_ = os.WriteFile(filepath.Join(destDir, "ok-exist.bin"), []byte("old-ok"), 0o600)
		swappedPath := filepath.Join(destDir, "swapped.bin")
		_ = os.WriteFile(swappedPath, []byte("original-occupant"), 0o600)
		unrelated := filepath.Join(destDir, "unrelated.bin")
		_ = os.WriteFile(unrelated, []byte("untouched"), 0o600)

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"f-exist":  {name: "ok-exist.bin", payload: []byte("new-ok")},
			"f-swap":   {name: "swapped.bin", payload: []byte("should-not-overwrite")},
			"f-absent": {name: "fresh.bin", payload: []byte("fresh-content")},
			"f-unsup":  {name: "doc.gdoc", unsupported: true},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		rawDrainCh := make(chan transfer.QueueDrainSummary, 4)
		var falseSuccess int
		a.mu.Lock()
		a.onQueueDrain = func(transfer.QueueDrainSummary, string, bool) { falseSuccess++ }
		a.mu.Unlock()
		a.manager.SetOnQueueDrain(func(s transfer.QueueDrainSummary) {
			rawDrainCh <- s
			a.handleQueueDrain(s)
		})

		prep, err := a.PrepareDownloadBatchReplace([]BatchDownloadItem{
			{RemoteFileID: "f-exist", Name: "ok-exist.bin"},
			{RemoteFileID: "f-swap", Name: "swapped.bin"},
			{RemoteFileID: "f-absent", Name: "fresh.bin"},
			{RemoteFileID: "f-unsup", Name: "doc.gdoc"},
		}, destDir)
		if err != nil {
			t.Fatalf("PrepareDownloadBatchReplace() = %v", err)
		}
		if prep.Items[2].ApprovalToken != "" {
			t.Fatalf("absent target unexpectedly received approval token: %+v", prep.Items[2])
		}

		// Swap the approved occupant on disk before consumption (replace with a different file identity).
		if err := os.Remove(swappedPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(swappedPath, []byte("new-third-party-occupant"), 0o600); err != nil {
			t.Fatal(err)
		}

		res, err := a.EnqueueDownloadBatch(prep.Items, destDir, "replace")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch() = %v", err)
		}
		// f-exist + f-absent admitted; f-swap + f-unsup rejected.
		assertBatchAccounting(t, res, 4, 2, 0, 2, 0)
		if res.Outcomes[1].Status != "rejected" {
			t.Fatalf("swapped target outcome = %+v, want rejected", res.Outcomes[1])
		}

		select {
		case s := <-rawDrainCh:
			if s.Completed != 2 || s.AdmissionFailed != 2 || s.AllSucceeded() {
				t.Fatalf("mixed drain = %+v, want Completed=2 AdmissionFailed=2 AllSucceeded=false", s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("mixed batch drain did not arrive")
		}
		if falseSuccess != 0 {
			t.Fatalf("false success fired %d times", falseSuccess)
		}
		gotSwap, _ := os.ReadFile(swappedPath)
		if string(gotSwap) != "new-third-party-occupant" {
			t.Fatalf("swapped occupant overwritten: got %q", gotSwap)
		}
		gotExist, _ := os.ReadFile(filepath.Join(destDir, "ok-exist.bin"))
		gotFresh, _ := os.ReadFile(filepath.Join(destDir, "fresh.bin"))
		gotUnrel, _ := os.ReadFile(unrelated)
		if string(gotExist) != "new-ok" || string(gotFresh) != "fresh-content" || string(gotUnrel) != "untouched" {
			t.Fatalf("unexpected disk state: exist=%q fresh=%q unrel=%q", gotExist, gotFresh, gotUnrel)
		}
		_, scopes, toks := a.pendingApprovalCounts()
		if scopes != 0 || toks != 0 {
			t.Fatalf("leaked batch approvals: scopes=%d toks=%d", scopes, toks)
		}
	})

	t.Run("OverlappingBatches_AndSinglePrompt_NeverEvictEachOther", func(t *testing.T) {
		dir := t.TempDir()
		dirA := filepath.Join(dir, "a")
		dirB := filepath.Join(dir, "b")
		dirS := filepath.Join(dir, "single")
		_ = os.MkdirAll(dirA, 0o700)
		_ = os.MkdirAll(dirB, 0o700)
		_ = os.MkdirAll(dirS, 0o700)

		const n = 260
		files := make(map[string]batchTestFile, 2*n+1)
		itemsA := make([]BatchDownloadItem, n)
		itemsB := make([]BatchDownloadItem, n)
		for i := 0; i < n; i++ {
			idA, nameA := fmt.Sprintf("a-%03d", i), fmt.Sprintf("a-%03d.bin", i)
			idB, nameB := fmt.Sprintf("b-%03d", i), fmt.Sprintf("b-%03d.bin", i)
			_ = os.WriteFile(filepath.Join(dirA, nameA), []byte("old-a"), 0o600)
			_ = os.WriteFile(filepath.Join(dirB, nameB), []byte("old-b"), 0o600)
			files[idA] = batchTestFile{name: nameA, payload: []byte("new-a")}
			files[idB] = batchTestFile{name: nameB, payload: []byte("new-b")}
			itemsA[i] = BatchDownloadItem{RemoteFileID: idA, Name: nameA}
			itemsB[i] = BatchDownloadItem{RemoteFileID: idB, Name: nameB}
		}
		_ = os.WriteFile(filepath.Join(dirS, "solo.bin"), []byte("old-solo"), 0o600)
		files["solo"] = batchTestFile{name: "solo.bin", payload: []byte("new-solo")}

		srv := newBatchDownloadDriveServer(files, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		a.manager.Shutdown()
		a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(_ context.Context, j *transfer.Job, _ func(int64)) error {
			return a.store.UpdateJobState(context.Background(), j.ID, transfer.StateCompleted, "", "")
		}, nil)
		a.manager.SetOnTerminal(a.handleJobTerminal)
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		// 1. Open single-file conflict prompt BEFORE preparing two 260-file batches.
		soloConflict, err := a.CheckDownloadConflict(dirS, "solo.bin")
		if err != nil || soloConflict.ApprovalToken == "" {
			t.Fatalf("CheckDownloadConflict(solo) = (%+v, %v)", soloConflict, err)
		}
		prepA, err := a.PrepareDownloadBatchReplace(itemsA, dirA)
		if err != nil {
			t.Fatalf("PrepareDownloadBatchReplace(A) = %v", err)
		}
		prepB, err := a.PrepareDownloadBatchReplace(itemsB, dirB)
		if err != nil {
			t.Fatalf("PrepareDownloadBatchReplace(B) = %v", err)
		}

		// 2. Consume Batch B first, then Batch A, then the single-file prompt: ZERO eviction!
		resB, err := a.EnqueueDownloadBatch(prepB.Items, dirB, "replace")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(B) = %v", err)
		}
		assertBatchAccounting(t, resB, n, n, 0, 0, 0)

		resA, err := a.EnqueueDownloadBatch(prepA.Items, dirA, "replace")
		if err != nil {
			t.Fatalf("EnqueueDownloadBatch(A) = %v", err)
		}
		assertBatchAccounting(t, resA, n, n, 0, 0, 0)

		if _, err := a.EnqueueDownloadWithPolicy("solo", dirS, "replace", soloConflict.ApprovalToken); err != nil {
			t.Fatalf("single-file prompt evicted by overlapping batches: %v", err)
		}

		singleCnt, scopeCnt, tokCnt := a.pendingApprovalCounts()
		if singleCnt != 0 || scopeCnt != 0 || tokCnt != 0 {
			t.Fatalf("leaked approvals after overlapping batches + single: single=%d scopes=%d toks=%d", singleCnt, scopeCnt, tokCnt)
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && a.manager.HasRunnable() {
			time.Sleep(15 * time.Millisecond)
		}
	})

	t.Run("CancelAndReset_ReleaseUnconsumedApprovals", func(t *testing.T) {
		dir := t.TempDir()
		destDir := filepath.Join(dir, "dest")
		_ = os.MkdirAll(destDir, 0o700)
		_ = os.WriteFile(filepath.Join(destDir, "x.bin"), []byte("old-x"), 0o600)

		srv := newBatchDownloadDriveServer(map[string]batchTestFile{
			"fx": {name: "x.bin", payload: []byte("new-x")},
		}, nil)
		defer srv.Close()

		a := reopenRC01App(t, filepath.Join(dir, "gdtm.db"))
		defer Shutdown(a, ctx)
		a.driveCli.BaseURL = srv.URL
		publishSyntheticAccount(t, a, "principal-A", "tok-A")

		prep, err := a.PrepareDownloadBatchReplace([]BatchDownloadItem{{RemoteFileID: "fx", Name: "x.bin"}}, destDir)
		if err != nil {
			t.Fatal(err)
		}
		_, scopes, toks := a.pendingApprovalCounts()
		if scopes != 1 || toks != 1 {
			t.Fatalf("expected 1 pending scope/token before cancel, got (%d, %d)", scopes, toks)
		}
		a.CancelDownloadBatchApprovals(prep.BatchID)
		_, scopes, toks = a.pendingApprovalCounts()
		if scopes != 0 || toks != 0 {
			t.Fatalf("expected 0 pending scope/token after cancel, got (%d, %d)", scopes, toks)
		}
		res, err := a.EnqueueDownloadBatch(prep.Items, destDir, "replace")
		if err != nil {
			t.Fatal(err)
		}
		assertBatchAccounting(t, res, 1, 0, 0, 1, 0)

		// Also verify ClearLocalData clears any unconsumed batch scope.
		if _, err := a.PrepareDownloadBatchReplace([]BatchDownloadItem{{RemoteFileID: "fx", Name: "x.bin"}}, destDir); err != nil {
			t.Fatal(err)
		}
		if err := a.ClearLocalData(); err != nil {
			t.Fatalf("ClearLocalData() = %v", err)
		}
		_, scopes, toks = a.pendingApprovalCounts()
		if scopes != 0 || toks != 0 {
			t.Fatalf("expected 0 pending scope/token after ClearLocalData, got (%d, %d)", scopes, toks)
		}
	})
}
