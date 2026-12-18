package transfer

import (
	"context"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsDiskFullClassification(t *testing.T) {
	ctx := context.Background()
	for _, code := range []error{windows.ERROR_HANDLE_DISK_FULL, windows.ERROR_DISK_FULL} {
		err := &os.PathError{Op: "write", Path: "private-marker", Err: code}
		store := newMemUploadStore(&Job{ID: "d", State: StateTransferring})
		retry := requestRetry{id: "d", store: store}
		if retry.fail(ctx, err) == nil {
			t.Fatal("write failure not returned")
		}
		j, e := store.GetJob(ctx, "d")
		if e != nil || j.State != StateFailedRecoverable || j.ErrorCategory != CategoryDiskFull {
			t.Errorf("code=%v state=%s category=%s", code, j.State, j.ErrorCategory)
		}
	}
}
