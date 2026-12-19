package transfer

import (
	"fmt"
	"time"
)

// Job represents a durable upload or download transfer record.
// All byte counts, offsets, and chunk sizes use int64 to support >4 GiB and multi-TiB files.
type Job struct {
	ID                  JobID     `json:"id"`
	Direction           Direction `json:"direction"`
	AccountID           string    `json:"accountId"`
	LocalPath           string    `json:"localPath"`
	PartPath            string    `json:"partPath,omitempty"`
	LocalFileIdentity   string    `json:"localFileIdentity,omitempty"`
	RemoteParentID      string    `json:"remoteParentId,omitempty"`
	RemoteFileID        string    `json:"remoteFileId,omitempty"`
	OriginalName        string    `json:"originalName"`
	MimeType            string    `json:"mimeType"`
	TotalBytes          int64     `json:"totalBytes"`
	ChunkSize           int64     `json:"chunkSize"`
	SourceChecksum      string    `json:"sourceChecksum,omitempty"`
	RemoteChecksum      string    `json:"remoteChecksum,omitempty"`
	RemoteVersion       string    `json:"remoteVersion,omitempty"`
	EncryptedSessionURI []byte    `json:"-"` // Never serialize or log session URIs.
	SessionLastActiveAt *time.Time `json:"sessionLastActiveAt,omitempty"`
	ConfirmedOffset     int64     `json:"confirmedOffset"`
	State               State     `json:"state"`
	VerificationLevel   string    `json:"verificationLevel,omitempty"`
	VerificationResult  string    `json:"verificationResult,omitempty"`
	RetryCount          int       `json:"retryCount"`
	ErrorCategory       string    `json:"errorCategory,omitempty"`
	SanitizedError      string    `json:"sanitizedError,omitempty"`
	FinalizationIntent  bool      `json:"finalizationIntent"`
	CreatedAt           time.Time `json:"createdAt"`
	UpdatedAt           time.Time `json:"updatedAt"`
	CheckpointAt        *time.Time `json:"checkpointAt,omitempty"`
	QueueOrder          int64     `json:"queueOrder,omitempty"`
}

// String returns a redacted summary of the job suitable for logs.
func (j Job) String() string {
	return fmt.Sprintf(
		"Job{id=%s dir=%s state=%s offset=%d/%d chunk=%d hasSession=%t}",
		j.ID, j.Direction, j.State, j.ConfirmedOffset, j.TotalBytes, j.ChunkSize, len(j.EncryptedSessionURI) > 0,
	)
}

// Job error categories and explicit user-approval markers persisted in ErrorCategory.
const (
	CategoryAccountMismatch   = "account_mismatch"
	CategoryAuthRequired      = "auth_required"
	CategoryPermission        = "permission"
	CategoryQuota             = "quota"
	CategorySessionExpired    = "session_expired"
	CategoryChecksumMissing   = "checksum_missing"
	CategoryChecksumMismatch  = "checksum_mismatch"
	CategorySourceChanged     = "source_changed"
	CategorySourceUnknown     = "source_unknown"
	CategoryRemoteChanged     = "remote_changed"
	CategoryVerificationFail  = "verification_failed"
	CategoryTargetExists      = "target_exists"
	CategoryLocalCorrupt      = "local_corrupt"
	CategoryLocalIO           = "local_io"
	CategoryDiskFull          = "disk_full"
	CategoryRateLimit         = "rate_limit"
	CategoryNoProgress        = "no_progress"
	CategorySecretError       = "secret_error"
	CategoryDriveError        = "drive_error"
	CategoryTransferError     = "transfer_error"
	CategoryRecoveryRequired  = "recovery_required"

	restartApproved  = "restart_approved"
	acceptUnverified = "accept_unverified"
)
