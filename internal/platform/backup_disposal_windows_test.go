//go:build windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TEST-01: In-place size modification preserves NTFS file ID; DeleteVerifiedBackup MUST reject it.
func TestBackupCleanupRejectsInPlaceModification(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, "doc.txt.gdtm-replace-1.bak")
	orig := []byte("original-backup-content")
	if err := os.WriteFile(backup, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	ident, err := CaptureTargetIdentity(backup)
	if err != nil {
		t.Fatalf("CaptureTargetIdentity() = %v", err)
	}

	// Modify in place, changing file size while preserving NTFS file identity.
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("-appended-by-user"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	afterID, err := StablePathIdentity(backup)
	if err != nil || afterID != ident.StableID {
		t.Fatalf("expected NTFS file ID unchanged after in-place modification: before=%q after=%q err=%v", ident.StableID, afterID, err)
	}

	err = DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix)
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("DeleteVerifiedBackup() = %v, want ErrIdentityMismatch", err)
	}

	got, err := os.ReadFile(backup)
	want := "original-backup-content-appended-by-user"
	if err != nil || string(got) != want {
		t.Fatalf("modified backup was deleted or altered: (%q, %v), want %q", got, err, want)
	}
}

// TEST-02: Same-size in-place modification with an observable last-write timestamp change MUST be rejected.
func TestBackupCleanupRejectsModifiedTimestamp(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, "same-size.txt.gdtm-replace-2.bak")
	orig := []byte("AAAAAAAA-12345678")
	if err := os.WriteFile(backup, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	ident, err := CaptureTargetIdentity(backup)
	if err != nil {
		t.Fatalf("CaptureTargetIdentity() = %v", err)
	}

	// Overwrite exact same byte length in place, then deterministically shift mtime without sleeping.
	f, err := os.OpenFile(backup, os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	replacement := []byte("BBBBBBBB-87654321")
	if len(replacement) != len(orig) {
		_ = f.Close()
		t.Fatalf("test setup error: len mismatch %d != %d", len(replacement), len(orig))
	}
	if _, err := f.WriteAt(replacement, 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	newModTime := time.Unix(0, ident.ModTimeUnix).Add(5 * time.Second)
	if err := os.Chtimes(backup, newModTime, newModTime); err != nil {
		t.Fatalf("os.Chtimes() = %v", err)
	}

	afterIdent, err := CaptureTargetIdentity(backup)
	if err != nil {
		t.Fatalf("CaptureTargetIdentity(after) = %v", err)
	}
	if afterIdent.StableID != ident.StableID {
		t.Fatalf("expected same NTFS identity: before=%q after=%q", ident.StableID, afterIdent.StableID)
	}
	if afterIdent.Size != ident.Size {
		t.Fatalf("expected same size: before=%d after=%d", ident.Size, afterIdent.Size)
	}
	if afterIdent.ModTimeUnix == ident.ModTimeUnix {
		t.Fatalf("expected distinct last-write timestamp after Chtimes")
	}

	err = DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix)
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("DeleteVerifiedBackup() = %v, want ErrIdentityMismatch", err)
	}

	got, err := os.ReadFile(backup)
	if err != nil || string(got) != string(replacement) {
		t.Fatalf("same-size modified backup was deleted or altered: (%q, %v)", got, err)
	}
}

// TEST-04 & TEST-06: Valid non-empty and zero-byte backups succeed; absent, hard-linked,
// reparse-point, directory, locked, and incomplete-metadata cases are handled safely.
func TestVerifiedBackupCleanupSucceeds(t *testing.T) {
	t.Run("non_empty_backup_deleted", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "valid.bak")
		if err := os.WriteFile(backup, []byte("verified-backup-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := CaptureTargetIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		if err := DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix); err != nil {
			t.Fatalf("DeleteVerifiedBackup(non-empty) = %v, want nil", err)
		}
		if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup still exists after verified deletion: err=%v", err)
		}
	})

	t.Run("zero_byte_backup_deleted", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "empty.bak")
		if err := os.WriteFile(backup, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := CaptureTargetIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		if ident.Size != 0 || ident.ModTimeUnix == 0 {
			t.Fatalf("unexpected zero-byte identity: %+v", ident)
		}
		if err := DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix); err != nil {
			t.Fatalf("DeleteVerifiedBackup(zero-byte) = %v, want nil", err)
		}
		if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("zero-byte backup still exists after verified deletion: err=%v", err)
		}
	})

	t.Run("already_absent_returns_not_exist", func(t *testing.T) {
		dir := t.TempDir()
		missing := filepath.Join(dir, "absent.bak")
		err := DeleteVerifiedBackup(missing, "win:00000001:00000000:00000001", 10, time.Now().UnixNano())
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("DeleteVerifiedBackup(absent) = %v, want os.ErrNotExist", err)
		}
	})

	t.Run("hard_linked_backup_rejected", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "linked.bak")
		alias := filepath.Join(dir, "alias.txt")
		if err := os.WriteFile(backup, []byte("shared-hardlink-data"), 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := CaptureTargetIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Link(backup, alias); err != nil {
			t.Fatalf("os.Link() failed (requires authorized NTFS environment): %v", err)
		}
		err = DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix)
		if !errors.Is(err, ErrIdentityMismatch) {
			t.Fatalf("DeleteVerifiedBackup(hard-linked) = %v, want ErrIdentityMismatch", err)
		}
		if _, err := os.Lstat(backup); err != nil {
			t.Fatalf("hard-linked backup was unexpectedly deleted: %v", err)
		}
		if got, err := os.ReadFile(alias); err != nil || string(got) != "shared-hardlink-data" {
			t.Fatalf("hard-link alias altered or missing: (%q, %v)", got, err)
		}
	})

	t.Run("reparse_point_rejected", func(t *testing.T) {
		dir := t.TempDir()
		realDir := filepath.Join(dir, "real-dir")
		if err := os.Mkdir(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		junction := filepath.Join(dir, "junction.bak")
		out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, realDir).CombinedOutput()
		if err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
		err = DeleteVerifiedBackup(junction, "win:00000001:00000000:00000001", 0, time.Now().UnixNano())
		if !errors.Is(err, ErrIdentityMismatch) {
			t.Fatalf("DeleteVerifiedBackup(reparse point) = %v, want ErrIdentityMismatch", err)
		}
		if _, err := os.Lstat(junction); err != nil {
			t.Fatalf("junction was unexpectedly deleted: %v", err)
		}
	})

	t.Run("locked_backup_returns_sharing_error_and_survives", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "locked.bak")
		if err := os.WriteFile(backup, []byte("locked-backup-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := CaptureTargetIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		// Open with write permission; DeleteVerifiedBackup uses FILE_SHARE_READ only so this MUST fail.
		lockFile, err := os.OpenFile(backup, os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lockFile.Close()

		err = DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix)
		if err == nil || errors.Is(err, ErrIdentityMismatch) || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("DeleteVerifiedBackup(locked) = %v, want transient sharing error", err)
		}
		if _, statErr := os.Lstat(backup); statErr != nil {
			t.Fatalf("locked backup disappeared: %v", statErr)
		}
	})

	t.Run("incomplete_metadata_rejected", func(t *testing.T) {
		dir := t.TempDir()
		backup := filepath.Join(dir, "meta.bak")
		if err := os.WriteFile(backup, []byte("meta"), 0o600); err != nil {
			t.Fatal(err)
		}
		ident, err := CaptureTargetIdentity(backup)
		if err != nil {
			t.Fatal(err)
		}
		if err := DeleteVerifiedBackup(backup, "", ident.Size, ident.ModTimeUnix); !errors.Is(err, ErrIdentityMismatch) {
			t.Fatalf("empty expectedID: got %v, want ErrIdentityMismatch", err)
		}
		if err := DeleteVerifiedBackup(backup, ident.StableID, -1, ident.ModTimeUnix); !errors.Is(err, ErrIdentityMismatch) {
			t.Fatalf("negative expectedSize: got %v, want ErrIdentityMismatch", err)
		}
		if err := DeleteVerifiedBackup(backup, ident.StableID, ident.Size, 0); !errors.Is(err, ErrIdentityMismatch) {
			t.Fatalf("zero expectedModTime: got %v, want ErrIdentityMismatch", err)
		}
		if _, err := os.Lstat(backup); err != nil {
			t.Fatalf("backup deleted despite incomplete metadata: %v", err)
		}
	})
}

// TEST-05: Handle-level protection blocks concurrent write and rename attempts while the
// verified handle is open, and never deletes an unrelated replacement file.
func TestBackupCleanupVerifiesMetadataOnSameHandle(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, "handle-protected.bak")
	if err := os.WriteFile(backup, []byte("original-protected-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	ident, err := CaptureTargetIdentity(backup)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	hook := func(p string) {
		if p == backup {
			close(entered)
			<-release
		}
	}
	onBeforeVerifiedBackupDispose.Store(&hook)
	t.Cleanup(func() {
		onBeforeVerifiedBackupDispose.Store(nil)
	})

	delDone := make(chan error, 1)
	go func() {
		delDone <- DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix)
	}()

	<-entered

	// While DeleteVerifiedBackup holds the protected handle (FILE_SHARE_READ only):
	// 1. A competing write open MUST be denied by Windows sharing mode.
	ptr, err := windows.UTF16PtrFromString(backup)
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	hWrite, writeErr := windows.CreateFile(
		ptr,
		windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if writeErr == nil {
		_ = windows.CloseHandle(hWrite)
		close(release)
		t.Fatalf("expected concurrent write open to be denied while DeleteVerifiedBackup holds protected handle")
	}

	// 2. A competing rename/swap at the same path MUST be denied by Windows sharing mode.
	swappedPath := filepath.Join(dir, "moved-away.bak")
	renameErr := os.Rename(backup, swappedPath)
	if renameErr == nil {
		close(release)
		t.Fatalf("expected concurrent rename to be denied while DeleteVerifiedBackup holds protected handle")
	}

	close(release)
	if err := <-delDone; err != nil {
		t.Fatalf("DeleteVerifiedBackup() = %v, want nil", err)
	}
	onBeforeVerifiedBackupDispose.Store(nil)
	if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verified backup still exists: %v", err)
	}

	// 3. If an unrelated replacement file is later created at the exact same path,
	// retrying DeleteVerifiedBackup with the old evidence MUST reject it and preserve the new file.
	unrelated := []byte("unrelated-new-file-at-same-path")
	if err := os.WriteFile(backup, unrelated, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := DeleteVerifiedBackup(backup, ident.StableID, ident.Size, ident.ModTimeUnix); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("DeleteVerifiedBackup(unrelated replacement) = %v, want ErrIdentityMismatch", err)
	}
	got, err := os.ReadFile(backup)
	if err != nil || string(got) != string(unrelated) {
		t.Fatalf("unrelated replacement file was deleted or altered: (%q, %v)", got, err)
	}
}
