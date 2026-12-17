package transfer

import (
	"context"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestR09WindowsDiskFull(t *testing.T) {
	ctx := context.Background()
	for _, code := range []error{windows.ERROR_HANDLE_DISK_FULL, windows.ERROR_DISK_FULL} {
		err := &os.PathError{Op: "write", Path: "private-marker", Err: code}
		store := newMemUploadStore(&Job{ID: "d", State: StateTransferring})
		retry := requestRetry{id: "d", store: store}
		if retry.fail(ctx, err) == nil {
			t.Fatal("write failure not returned")
		}
		j, e := store.GetJob(ctx, "d")
		if e != nil || j.State != StateFailedRecoverable || j.ErrorCategory != "disk_full" || ClassifyError(err) != ClassDiskOrPermission {
			t.Errorf("code=%v state=%s category=%s class=%d", code, j.State, j.ErrorCategory, ClassifyError(err))
		}
	}
}
