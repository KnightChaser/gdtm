package transfer

import "time"

const (
	ReplacePhaseIntent           = "intent"
	ReplacePhaseCommitted        = "committed"
	ReplacePhaseRecoveryRequired = "recovery_required"
)

// ReplaceJournal durably associates a download job with its approved destination A,
// planned unique backup path, and verified part B before any filesystem mutation.
type ReplaceJournal struct {
	JobID           JobID
	CanonicalTarget string
	TargetPath      string
	BackupPath      string
	OrigIdentity    string
	OrigSize        int64
	OrigModTime     int64
	PartPath        string
	PartIdentity    string
	VerifiedDigest  string
	VerifiedSize    int64
	Phase           string
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}
