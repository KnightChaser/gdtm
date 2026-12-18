package transfer

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/integrity"
)

const acceptUnverified = "accept_unverified"

type evidenceStore interface {
	stateWriter
	SaveEvidence(context.Context, *Job) error
}

func mismatch(ctx context.Context, store evidenceStore, j *Job, category, message string) error {
	j.VerificationResult = "mismatch"
	cause := errors.New(message)
	if err := store.SaveEvidence(ctx, j); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, store.UpdateJobState(ctx, j.ID, StateActionRequired, category, message))
}

// RemoteDigest prefers SHA-256 when Drive supplies both hashes.
func RemoteDigest(e *drive.RemoteEntry) string {
	if e.SHA256Checksum != "" {
		return e.SHA256Checksum
	}
	return e.MD5Checksum
}

// A missing digest is a decision point. Only a separate, account-validated
// command may accept that outcome after a fresh metadata and local check.
func verifyContent(ctx context.Context, store evidenceStore, j *Job, sha, md5 string, e *drive.RemoteEntry) (bool, error) {
	outcome, err := integrity.VerifyContent(sha, md5, e.SHA256Checksum, e.MD5Checksum)
	j.RemoteChecksum = RemoteDigest(e)
	j.VerificationLevel = outcome.Level
	j.VerificationResult = outcome.Result
	if err != nil {
		return false, errors.Join(err, mismatch(ctx, store, j, "checksum_mismatch", "Content checksum mismatch"))
	}
	if outcome.Level == "size_only" {
		if j.ErrorCategory != acceptUnverified {
			if err := store.SaveEvidence(ctx, j); err != nil {
				return false, err
			}
			return false, store.UpdateJobState(ctx, j.ID, StateActionRequired, "checksum_missing", "Drive did not supply a checksum. Content is unverified.")
		}
		j.VerificationResult = "acknowledged_unverified"
	}
	if j.Direction == DirectionDownload {
		j.FinalizationIntent = true
	}
	return true, store.SaveEvidence(ctx, j)
}

// Read the same open handle as the PUTs. Check the path binding on both
// sides of the scan to detect replacement, truncation and concurrent writes.
func fingerprint(ctx context.Context, phase HashPhase, src UploadSource) (string, string, error) {
	validate := func() error {
		if file, ok := src.(interface{ Validate() error }); ok {
			return file.Validate()
		}
		return nil
	}
	if err := validate(); err != nil {
		return "", "", err
	}
	section := io.NewSectionReader(src, 0, src.Size())
	tracked, finish := trackHashReader(ctx, phase, src.Size(), section)
	defer finish()
	sha, md5, err := integrity.NewStreamingVerifier().HashReader(ctx, tracked)
	if err != nil {
		return "", "", err
	}
	pos, err := section.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", "", err
	}
	if pos != src.Size() {
		return "", "", io.ErrUnexpectedEOF
	}
	return sha, md5, validate()
}

func (u *Uploader) bindSource(ctx context.Context, j *Job, src UploadSource) error {
	if src.Size() != j.TotalBytes {
		return mismatch(ctx, u.store, j, "source_changed", "Source file size changed")
	}
	if j.SourceChecksum == "" && (j.RemoteFileID != "" || len(j.EncryptedSessionURI) > 0 || j.ConfirmedOffset != 0) {
		return mismatch(ctx, u.store, j, "source_unknown", "Original fingerprint unavailable. Start a new job.")
	}
	phase := PhaseFingerprint
	if j.SourceChecksum != "" {
		phase = PhaseRevalidate
	}
	sha, _, err := fingerprint(ctx, phase, src)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || j.SourceChecksum != "" && sha != j.SourceChecksum {
		return errors.Join(err, mismatch(ctx, u.store, j, "source_changed", "Source changed before upload"))
	}
	j.SourceChecksum = sha
	return u.store.SaveEvidence(ctx, j)
}

func (r *uploadRun) checkParent(ctx context.Context, e *drive.RemoteEntry) error {
	parent := r.req.ParentID
	if parent == "" || slices.Contains(e.Parents, parent) {
		return nil
	}
	// Drive expands the root alias to an account-specific opaque ID.
	if parent == "root" {
		root, err := retryRead(ctx, r.retry, StateVerifying, func() (*drive.RemoteEntry, error) { return r.drive.GetFileMetadata(ctx, "root") })
		if err != nil {
			return r.retry.fail(ctx, err)
		}
		if root != nil && root.ID != "" && slices.Contains(e.Parents, root.ID) {
			return nil
		}
	}
	return mismatch(ctx, r.store, r.job, "verification_failed", "Unexpected Drive parent")
}

func checksumConflicts(a, b string) bool {
	return a != "" && b != "" && !strings.EqualFold(a, b)
}

// Fill omissions without discarding contradictory evidence from a PUT.
func (r *uploadRun) metadata(ctx context.Context, e *drive.RemoteEntry) (*drive.RemoteEntry, error) {
	j := r.job
	if e == nil {
		e = &drive.RemoteEntry{SizeMissing: true}
	}
	j.RemoteChecksum = RemoteDigest(e)
	if (e.ID != "" && e.ID != r.req.FileID) || (!e.SizeMissing && e.Size != j.TotalBytes) || e.Trashed {
		return nil, mismatch(ctx, r.store, j, "verification_failed", "Unexpected upload receipt")
	}
	if len(e.Parents) > 0 {
		if err := r.checkParent(ctx, e); err != nil {
			return nil, err
		}
	}
	needParent := r.req.ParentID != "" && len(e.Parents) == 0
	if e.ID != "" && !e.SizeMissing && e.SHA256Checksum != "" && !needParent {
		return e, nil
	}

	full, err := r.lookup(ctx, StateVerifying)
	if err != nil {
		return nil, r.retry.fail(ctx, err)
	}
	if full == nil {
		return nil, mismatch(ctx, r.store, j, "verification_failed", "Missing Drive metadata")
	}
	if checksumConflicts(e.SHA256Checksum, full.SHA256Checksum) ||
		checksumConflicts(e.MD5Checksum, full.MD5Checksum) ||
		e.Version != "" && full.Version != e.Version {
		return nil, mismatch(ctx, r.store, j, "remote_changed", "Drive metadata conflicts with upload receipt")
	}
	if err := r.checkParent(ctx, full); err != nil {
		return nil, err
	}
	merged := *full
	if merged.SHA256Checksum == "" {
		merged.SHA256Checksum = e.SHA256Checksum
	}
	if merged.MD5Checksum == "" {
		merged.MD5Checksum = e.MD5Checksum
	}
	return &merged, nil
}

// Every upload completion path, including recovery, enters this gate.
func (r *uploadRun) complete(ctx context.Context, e *drive.RemoteEntry) (*drive.RemoteEntry, error) {
	j := r.job
	if err := r.store.UpdateJobState(ctx, j.ID, StateVerifying, "", ""); err != nil {
		return nil, err
	}
	e, err := r.metadata(ctx, e)
	if err != nil {
		return nil, err
	}
	if e == nil || e.ID != r.req.FileID || e.SizeMissing || e.Size != j.TotalBytes || e.Trashed || e.IsFolder || e.IsShortcut || e.IsGoogleNative {
		return nil, mismatch(ctx, r.store, j, "verification_failed", "Remote file identity or size mismatch")
	}
	j.RemoteChecksum = RemoteDigest(e)
	if err := r.store.UpdateConfirmedOffset(ctx, j.ID, j.TotalBytes, r.now().UTC()); err != nil {
		return nil, err
	}
	sha, md5, err := fingerprint(ctx, PhaseVerifyUpload, r.src)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || sha != j.SourceChecksum {
		return nil, errors.Join(err, mismatch(ctx, r.store, j, "source_changed", "Source changed during upload"))
	}
	if j.RemoteVersion != "" && j.RemoteVersion != e.Version {
		return nil, mismatch(ctx, r.store, j, "remote_changed", "Drive version changed")
	}
	j.RemoteVersion = e.Version
	ready, err := verifyContent(ctx, r.store, j, sha, md5, e)
	if err != nil {
		return nil, err
	}
	if !ready {
		return e, nil
	}
	if err := r.store.UpdateJobState(ctx, j.ID, StateCompleted, "", ""); err != nil {
		return nil, err
	}
	return e, nil
}
