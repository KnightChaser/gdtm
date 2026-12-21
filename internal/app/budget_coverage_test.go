package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestRequestCostCoverage(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "budget_cov.db")

	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/files/leaf":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "leaf", "name": "Leaf", "mimeType": "application/vnd.google-apps.folder",
				"parents": []string{"mid"}, "trashed": false,
			})
		case r.URL.Path == "/files/mid":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "mid", "name": "Mid", "mimeType": "application/vnd.google-apps.folder",
				"parents": []string{"root"}, "trashed": false,
			})
		case r.URL.Path == "/files/root":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "root", "name": "My Drive", "mimeType": "application/vnd.google-apps.folder",
				"trashed": false,
			})
		case r.URL.Path == "/files" && strings.Contains(r.URL.RawQuery, "q="):
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}})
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

	acctJSON, _ := json.Marshal(&auth.Account{ID: "acct-1", DisplayEmail: "user@example.com"})
	tokJSON, _ := json.Marshal(&auth.Token{AccessToken: "tok", RefreshToken: "ref", Expiry: time.Now().Add(time.Hour)})
	_ = a.store.SaveSecret(ctx, "oauth_account", acctJSON)
	_ = a.store.SaveSecret(ctx, "oauth_token", tokJSON)
	a.driveCli.BaseURL = srv.URL

	// Track exact BeforeRequest invocations vs HTTP transport calls.
	origBefore := a.driveCli.BeforeRequest
	var admitCalls atomic.Int32
	a.driveCli.BeforeRequest = func(reqCtx context.Context, op string, cost int) error {
		err := origBefore(reqCtx, op, cost)
		if err == nil {
			admitCalls.Add(1)
		}
		return err
	}

	// 1. Multi-level ValidateFolder (leaf -> mid -> root): 2 metadata calls (root is stop sentinel).
	if _, err := a.driveCli.ValidateFolder(ctx, "leaf"); err != nil {
		t.Fatalf("ValidateFolder(leaf) = %v", err)
	}
	if httpCalls.Load() != admitCalls.Load() || int(httpCalls.Load()) != a.reqBudget.Used() {
		t.Fatalf("after ValidateFolder: http=%d admit=%d budgetUsed=%d (must match 1:1)", httpCalls.Load(), admitCalls.Load(), a.reqBudget.Used())
	}

	// 2. Browser ListDriveFolder on root: 1 list call, debited once.
	if _, err := a.ListDriveFolder("root", ""); err != nil {
		t.Fatalf("ListDriveFolder(root) = %v", err)
	}
	if httpCalls.Load() != admitCalls.Load() || int(httpCalls.Load()) != a.reqBudget.Used() {
		t.Fatalf("after ListDriveFolder: http=%d admit=%d budgetUsed=%d", httpCalls.Load(), admitCalls.Load(), a.reqBudget.Used())
	}

	// 3. Cancelled preflight must NOT consume budget or hit transport.
	beforeUsed := a.reqBudget.Used()
	beforeHTTP := httpCalls.Load()
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := a.driveCli.ValidateFolder(cancelCtx, "leaf"); err == nil {
		t.Fatal("ValidateFolder(cancelled) = nil, want error")
	}
	if a.reqBudget.Used() != beforeUsed || httpCalls.Load() != beforeHTTP {
		t.Fatalf("cancelled preflight consumed budget or sent HTTP: used=%d->%d http=%d->%d", beforeUsed, a.reqBudget.Used(), beforeHTTP, httpCalls.Load())
	}

	// 4. Batch reuse: EnqueueUploadBatch of 5 files validates folder once (leaf -> mid -> root = 3 metadata calls),
	// never once per file. A controlled barrier runner holds admitted workers without issuing worker HTTP traffic.
	srcDir := filepath.Join(dir, "batch")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 5)
	for i := range paths {
		p := filepath.Join(srcDir, "f"+string(rune('0'+i))+".txt")
		if err := os.WriteFile(p, []byte("abc"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}
	releaseWorkers := make(chan struct{})
	a.manager.Shutdown()
	a.manager = transfer.NewPersistentManager(a.store, a.authSvc.ValidateAccount, func(rctx context.Context, _ *transfer.Job, _ func(int64)) error {
		select {
		case <-releaseWorkers:
		case <-rctx.Done():
		}
		return context.Canceled
	}, nil)
	defer close(releaseWorkers)

	beforeBatchHTTP := httpCalls.Load()
	beforeBatchAdmit := admitCalls.Load()
	beforeBatchBudget := a.reqBudget.Used()

	batchRes, err := a.EnqueueUploadBatch(paths, "leaf")
	if err != nil {
		t.Fatalf("EnqueueUploadBatch(5 files) = %v", err)
	}
	if len(batchRes.Jobs) != 5 || len(batchRes.Errors) != 0 {
		t.Fatalf("EnqueueUploadBatch result = (jobs=%d, errs=%d), want (5, 0)", len(batchRes.Jobs), len(batchRes.Errors))
	}

	deltaHTTP := httpCalls.Load() - beforeBatchHTTP
	deltaAdmit := admitCalls.Load() - beforeBatchAdmit
	deltaBudget := a.reqBudget.Used() - beforeBatchBudget
	// leaf -> mid -> root is 3 metadata calls total (1 target + 2 ancestors).
	// Moving ValidateFolder into the per-file loop would yield 15 calls and fail this check.
	if deltaHTTP != 3 || deltaAdmit != 3 || deltaBudget != 3 {
		t.Fatalf("batch 5-file folder validation deltas: http=%d admit=%d budget=%d, want (3, 3, 3)", deltaHTTP, deltaAdmit, deltaBudget)
	}
	if httpCalls.Load() != admitCalls.Load() || int(httpCalls.Load()) != a.reqBudget.Used() {
		t.Fatalf("final mismatch: http=%d admit=%d budgetUsed=%d", httpCalls.Load(), admitCalls.Load(), a.reqBudget.Used())
	}
}
