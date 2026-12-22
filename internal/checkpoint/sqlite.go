package checkpoint

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
	_ "modernc.org/sqlite"
)

var (
	// ErrNotFound is returned when a requested job, preference, or secret does not exist.
	ErrNotFound = transfer.ErrJobNotFound
	// ErrInvalidOffset is returned when a checkpoint offset is negative or exceeds total bytes.
	ErrInvalidOffset = errors.New("invalid checkpoint offset")
	// ErrCorruptDB is returned when the SQLite database fails integrity verification.
	ErrCorruptDB = errors.New("database failed integrity check")
)

// SQLiteStore implements durable checkpoint persistence using modernc.org/sqlite.
type SQLiteStore struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database at dbPath, configures WAL + synchronous=FULL,
// and verifies integrity without destructively resetting a corrupt file.
func Open(ctx context.Context, dbPath string) (*SQLiteStore, error) {
	if dbPath == "" {
		return nil, errors.New("dbPath must not be empty")
	}
	dir := filepath.Dir(dbPath)
	if info, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("db directory unavailable: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("db parent is not a directory: %s", dir)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	var checkResult string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&checkResult); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrCorruptDB, err)
	}
	if checkResult != "ok" {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %s", ErrCorruptDB, checkResult)
	}

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=FULL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("configure %s: %w", p, err)
		}
	}

	return &SQLiteStore{db: db}, nil
}

// Close closes the underlying SQLite database.
func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Migrate applies versioned schema migrations inside explicit transactions.
func (s *SQLiteStore) Migrate(ctx context.Context) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version INTEGER PRIMARY KEY,
				applied_at INTEGER NOT NULL
			);
		`); err != nil {
			return err
		}

		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 1;`).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			const v1Schema = `
			CREATE TABLE jobs (
				id TEXT PRIMARY KEY,
				direction TEXT NOT NULL,
				account_id TEXT NOT NULL,
				local_path TEXT NOT NULL,
				part_path TEXT NOT NULL DEFAULT '',
				local_file_identity TEXT NOT NULL DEFAULT '',
				remote_parent_id TEXT NOT NULL DEFAULT '',
				remote_file_id TEXT NOT NULL DEFAULT '',
				original_name TEXT NOT NULL,
				mime_type TEXT NOT NULL DEFAULT '',
				total_bytes INTEGER NOT NULL,
				chunk_size INTEGER NOT NULL,
				source_checksum TEXT NOT NULL DEFAULT '',
				remote_checksum TEXT NOT NULL DEFAULT '',
				remote_version TEXT NOT NULL DEFAULT '',
				encrypted_session_uri BLOB,
				session_last_active_at INTEGER,
				confirmed_offset INTEGER NOT NULL DEFAULT 0,
				state TEXT NOT NULL,
				verification_level TEXT NOT NULL DEFAULT '',
				verification_result TEXT NOT NULL DEFAULT '',
				retry_count INTEGER NOT NULL DEFAULT 0,
				error_category TEXT NOT NULL DEFAULT '',
				sanitized_error TEXT NOT NULL DEFAULT '',
				finalization_intent INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				checkpoint_at INTEGER
			);

			CREATE TABLE preferences (
				key TEXT PRIMARY KEY,
				value TEXT NOT NULL,
				updated_at INTEGER NOT NULL
			);

			CREATE TABLE secrets (
				key TEXT PRIMARY KEY,
				ciphertext BLOB NOT NULL,
				updated_at INTEGER NOT NULL
			);
		`
			if _, err := tx.ExecContext(ctx, v1Schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (1, ?);`, time.Now().UnixNano()); err != nil {
				return err
			}
		}

		var v2Count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 2;`).Scan(&v2Count); err != nil {
			return err
		}
		if v2Count == 0 {
			const v2Schema = `
				ALTER TABLE jobs ADD COLUMN queue_order INTEGER NOT NULL DEFAULT 0;
				UPDATE jobs SET queue_order = created_at WHERE queue_order = 0;
			`
			if _, err := tx.ExecContext(ctx, v2Schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (2, ?);`, time.Now().UnixNano()); err != nil {
				return err
			}
		}

		var v3Count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 3;`).Scan(&v3Count); err != nil {
			return err
		}
		if v3Count == 0 {
			const v3Schema = `
				CREATE TABLE cleanup_intents (
					job_id TEXT PRIMARY KEY,
					part_path TEXT NOT NULL DEFAULT '',
					part_size INTEGER NOT NULL DEFAULT -1,
					part_mod_time INTEGER NOT NULL DEFAULT 0,
					encrypted_session_uri BLOB,
					last_error TEXT NOT NULL DEFAULT '',
					created_at INTEGER NOT NULL
				);
			`
			if _, err := tx.ExecContext(ctx, v3Schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (3, ?);`, time.Now().UnixNano()); err != nil {
				return err
			}
		}

		var v4Count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 4;`).Scan(&v4Count); err != nil {
			return err
		}
		if v4Count == 0 {
			const v4Schema = `
				ALTER TABLE cleanup_intents ADD COLUMN part_identity TEXT NOT NULL DEFAULT '';
			`
			if _, err := tx.ExecContext(ctx, v4Schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (4, ?);`, time.Now().UnixNano()); err != nil {
				return err
			}
		}

		var v5Count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 5;`).Scan(&v5Count); err != nil {
			return err
		}
		if v5Count == 0 {
			const v5Schema = `
				ALTER TABLE cleanup_intents ADD COLUMN account_id TEXT NOT NULL DEFAULT '';
			`
			if _, err := tx.ExecContext(ctx, v5Schema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (5, ?);`, time.Now().UnixNano()); err != nil {
				return err
			}
		}

		var v6Count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 6;`).Scan(&v6Count); err != nil {
			return err
		}
		if v6Count > 0 {
			return nil
		}
		const v6Schema = `
			CREATE TABLE IF NOT EXISTS replace_journals (
				job_id           TEXT PRIMARY KEY,
				canonical_target TEXT NOT NULL,
				target_path      TEXT NOT NULL,
				backup_path      TEXT NOT NULL,
				orig_identity    TEXT NOT NULL,
				orig_size        INTEGER NOT NULL,
				orig_mod_time    INTEGER NOT NULL,
				part_path        TEXT NOT NULL,
				part_identity    TEXT NOT NULL,
				verified_digest  TEXT NOT NULL,
				verified_size    INTEGER NOT NULL,
				phase            TEXT NOT NULL DEFAULT 'intent',
				last_error       TEXT NOT NULL DEFAULT '',
				created_at       INTEGER NOT NULL,
				updated_at       INTEGER NOT NULL
			);
		`
		if _, err := tx.ExecContext(ctx, v6Schema); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (6, ?);`, time.Now().UnixNano())
		return err
	})
}

// WithTx executes fn inside an explicit SQLite transaction, rolling back on error or panic.
func (s *SQLiteStore) WithTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// CreateJob inserts a new transfer job.
func (s *SQLiteStore) CreateJob(ctx context.Context, j *transfer.Job) error {
	if j == nil {
		return errors.New("job must not be nil")
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		order := j.QueueOrder
		if order == 0 {
			var maxOrder int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(queue_order), 0) FROM jobs;`).Scan(&maxOrder); err != nil {
				return err
			}
			order = j.CreatedAt.UnixNano()
			if maxOrder+1 > order {
				order = maxOrder + 1
			}
			j.QueueOrder = order
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO jobs (
				id, direction, account_id, local_path, part_path, local_file_identity,
				remote_parent_id, remote_file_id, original_name, mime_type,
				total_bytes, chunk_size, source_checksum, remote_checksum, remote_version,
				encrypted_session_uri, session_last_active_at, confirmed_offset, state,
				verification_level, verification_result, retry_count, error_category,
				sanitized_error, finalization_intent, created_at, updated_at, checkpoint_at, queue_order
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
		`,
			string(j.ID), string(j.Direction), j.AccountID, j.LocalPath, j.PartPath, j.LocalFileIdentity,
			j.RemoteParentID, j.RemoteFileID, j.OriginalName, j.MimeType,
			j.TotalBytes, j.ChunkSize, j.SourceChecksum, j.RemoteChecksum, j.RemoteVersion,
			j.EncryptedSessionURI, toNullUnixNano(j.SessionLastActiveAt), j.ConfirmedOffset, string(j.State),
			j.VerificationLevel, j.VerificationResult, j.RetryCount, j.ErrorCategory,
			j.SanitizedError, boolToInt(j.FinalizationIntent), j.CreatedAt.UnixNano(), j.UpdatedAt.UnixNano(), toNullUnixNano(j.CheckpointAt), order,
		)
		return err
	})
}

// GetJob retrieves a job by ID.
func (s *SQLiteStore) GetJob(ctx context.Context, id transfer.JobID) (*transfer.Job, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			id, direction, account_id, local_path, part_path, local_file_identity,
			remote_parent_id, remote_file_id, original_name, mime_type,
			total_bytes, chunk_size, source_checksum, remote_checksum, remote_version,
			encrypted_session_uri, session_last_active_at, confirmed_offset, state,
			verification_level, verification_result, retry_count, error_category,
			sanitized_error, finalization_intent, created_at, updated_at, checkpoint_at, queue_order
		FROM jobs WHERE id = ?;
	`, string(id))

	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

// ListJobs returns all jobs ordered by creation time ascending.
func (s *SQLiteStore) ListJobs(ctx context.Context) ([]*transfer.Job, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, direction, account_id, local_path, part_path, local_file_identity,
			remote_parent_id, remote_file_id, original_name, mime_type,
			total_bytes, chunk_size, source_checksum, remote_checksum, remote_version,
			encrypted_session_uri, session_last_active_at, confirmed_offset, state,
			verification_level, verification_result, retry_count, error_category,
			sanitized_error, finalization_intent, created_at, updated_at, checkpoint_at, queue_order
		FROM jobs ORDER BY queue_order ASC, created_at ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []*transfer.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// UpdateJobState atomically validates and transitions a job's state.
func (s *SQLiteStore) UpdateJobState(ctx context.Context, id transfer.JobID, to transfer.State, errCategory, sanitizedErr string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var currentRaw string
		err := tx.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?;`, string(id)).Scan(&currentRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		current := transfer.State(currentRaw)
		if err := transfer.ValidateTransition(current, to); err != nil {
			return err
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET state = ?, error_category = ?, sanitized_error = ?, updated_at = ?,
                retry_count = retry_count + CASE WHEN ? = 'RetryWaiting' THEN 1 ELSE 0 END
			WHERE id = ?;
		`, string(to), errCategory, sanitizedErr, time.Now().UnixNano(), string(to), string(id))
		if err != nil {
			return err
		}
		if n, rerr := res.RowsAffected(); rerr != nil {
			return rerr
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// CancelJobRecord transitions any non-terminal job to Cancelled inside a transaction.
func (s *SQLiteStore) CancelJobRecord(ctx context.Context, id transfer.JobID) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var currentRaw string
		err := tx.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?;`, string(id)).Scan(&currentRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		current := transfer.State(currentRaw)
		if current == transfer.StateCancelled {
			return nil
		}
		if current == transfer.StateCompleted {
			return fmt.Errorf("%w: cannot cancel completed job", transfer.ErrInvalidTransition)
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE jobs SET state = ?, updated_at = ? WHERE id = ?;
		`, string(transfer.StateCancelled), time.Now().UnixNano(), string(id))
		return err
	})
}

// checkNoUnresolvedReplaceJournalsTx verifies inside an active write transaction that none of
// the target job IDs own an unresolved replace_journals row. Any lookup failure fails closed.
func checkNoUnresolvedReplaceJournalsTx(ctx context.Context, tx *sql.Tx, ids []transfer.JobID) error {
	if len(ids) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `SELECT phase FROM replace_journals WHERE job_id = ?;`)
	if err != nil {
		return fmt.Errorf("%w: check replacement journals: %v", transfer.ErrRecoveryRequired, err)
	}
	defer stmt.Close()
	for _, id := range ids {
		var phase string
		err := stmt.QueryRowContext(ctx, string(id)).Scan(&phase)
		if err == nil {
			return fmt.Errorf("%w: job %s has an unresolved replacement recovery journal (%s); resolve recovery before removing", transfer.ErrRecoveryRequired, id, phase)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: could not verify replacement journal for job %s: %v", transfer.ErrRecoveryRequired, id, err)
		}
	}
	return nil
}

// DeleteJob permanently removes a job record from SQLite.
func (s *SQLiteStore) DeleteJob(ctx context.Context, id transfer.JobID) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := checkNoUnresolvedReplaceJournalsTx(ctx, tx, []transfer.JobID{id}); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE id = ?;`, string(id))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// UpdateConfirmedOffset atomically updates confirmed_offset and checkpoint_at after validating bounds.
func (s *SQLiteStore) UpdateConfirmedOffset(ctx context.Context, id transfer.JobID, offset int64, checkpointAt time.Time) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var totalBytes int64
		err := tx.QueryRowContext(ctx, `SELECT total_bytes FROM jobs WHERE id = ?;`, string(id)).Scan(&totalBytes)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if offset < 0 || offset > totalBytes {
			return fmt.Errorf("%w: offset %d outside [0, %d]", ErrInvalidOffset, offset, totalBytes)
		}

		now := time.Now().UnixNano()
		_, err = tx.ExecContext(ctx, `
			UPDATE jobs
			SET confirmed_offset = ?, checkpoint_at = ?, updated_at = ?
			WHERE id = ?;
		`, offset, checkpointAt.UnixNano(), now, string(id))
		return err
	})
}

// SaveEncryptedSessionURI persists an opaque DPAPI-encrypted session URI.
func (s *SQLiteStore) SaveEncryptedSessionURI(ctx context.Context, id transfer.JobID, ciphertext []byte, activityAt time.Time) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET encrypted_session_uri = ?, session_last_active_at = ?, updated_at = ?
			WHERE id = ?;
		`, ciphertext, activityAt.UnixNano(), time.Now().UnixNano(), string(id))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SaveEvidence updates only integrity fields, preserving concurrent lifecycle changes.
func (s *SQLiteStore) SaveEvidence(ctx context.Context, j *transfer.Job) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET source_checksum = ?, remote_checksum = ?, remote_version = ?,
			    verification_level = ?, verification_result = ?, finalization_intent = ?,
			    local_file_identity = CASE WHEN local_file_identity = '' THEN ? ELSE local_file_identity END,
			    updated_at = ?
			WHERE id = ? AND (source_checksum = '' OR source_checksum = ?)
		`,
			j.SourceChecksum, j.RemoteChecksum, j.RemoteVersion, j.VerificationLevel, j.VerificationResult,
			boolToInt(j.FinalizationIntent), j.LocalFileIdentity, time.Now().UnixNano(), string(j.ID), j.SourceChecksum)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("integrity checkpoint rejected")
		}
		return nil
	})
}

// SaveRemoteFileID persists the pre-generated Drive file ID before initiating an upload.
func (s *SQLiteStore) SaveRemoteFileID(ctx context.Context, id transfer.JobID, remoteFileID string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET remote_file_id = ?, updated_at = ?
			WHERE id = ?;
		`, remoteFileID, time.Now().UnixNano(), string(id))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// RecoverInterruptedJobs pauses stranded jobs and finishes pending cancellations atomically.
func (s *SQLiteStore) RecoverInterruptedJobs(ctx context.Context) (int64, error) {
	var affected int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET state = CASE WHEN state = ? THEN ? ELSE ? END, updated_at = ?
			WHERE state IN (?, ?, ?, ?, ?, ?, ?)
			  AND id NOT IN (SELECT job_id FROM replace_journals);
 `,
			string(transfer.StateCancelling), string(transfer.StateCancelled),
			string(transfer.StatePaused), time.Now().UnixNano(), string(transfer.StateQueued),
			string(transfer.StatePreparing),
			string(transfer.StateTransferring),
			string(transfer.StateRetryWaiting),
			string(transfer.StateVerifying),
			string(transfer.StatePausing),
			string(transfer.StateCancelling),
		)
		if err != nil {
			return err
		}
		affected, err = res.RowsAffected()
		return err
	})
	return affected, err
}

// SetPreference stores a key-value preference.
func (s *SQLiteStore) SetPreference(ctx context.Context, key, value string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO preferences (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
		`, key, value, time.Now().UnixNano())
		return err
	})
}

// GetPreference retrieves a preference value by key.
func (s *SQLiteStore) GetPreference(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM preferences WHERE key = ?;`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return val, err
}

// SaveSecret stores an encrypted secret blob.
func (s *SQLiteStore) SaveSecret(ctx context.Context, key string, ciphertext []byte) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO secrets (key, ciphertext, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at;
		`, key, ciphertext, time.Now().UnixNano())
		return err
	})
}

// SaveSecrets stores multiple encrypted secret blobs atomically in one SQLite transaction.
func (s *SQLiteStore) SaveSecrets(ctx context.Context, items map[string][]byte) error {
	if len(items) == 0 {
		return nil
	}
	now := time.Now().UnixNano()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO secrets (key, ciphertext, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at;
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for k, ct := range items {
			if _, err := stmt.ExecContext(ctx, k, ct, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteSecrets removes multiple secrets atomically in one SQLite transaction.
func (s *SQLiteStore) DeleteSecrets(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `DELETE FROM secrets WHERE key = ?;`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, k := range keys {
			if _, err := stmt.ExecContext(ctx, k); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetSecret retrieves an encrypted secret blob by key.
func (s *SQLiteStore) GetSecret(ctx context.Context, key string) ([]byte, error) {
	var ciphertext []byte
	err := s.db.QueryRowContext(ctx, `SELECT ciphertext FROM secrets WHERE key = ?;`, key).Scan(&ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return ciphertext, err
}

// DeleteSecret removes a stored secret by key.
func (s *SQLiteStore) DeleteSecret(ctx context.Context, key string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM secrets WHERE key = ?;`, key)
		return err
	})
}

// BatchUpdateJobState transitions multiple jobs to target state in a single SQLite transaction.
func (s *SQLiteStore) BatchUpdateJobState(ctx context.Context, ids []transfer.JobID, to transfer.State) error {
	if len(ids) == 0 {
		return nil
	}
	now := time.Now().UTC().UnixNano()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			UPDATE jobs
			SET state = ?, error_category = '', sanitized_error = '', updated_at = ?
			WHERE id = ?;
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range ids {
			if _, err := stmt.ExecContext(ctx, string(to), now, string(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// CleanupIntent records durable post-commit file/session cleanup work for a removed job.
type CleanupIntent struct {
	JobID               transfer.JobID
	AccountID           string
	PartPath            string
	PartIdentity        string
	PartSize            int64
	PartModTime         int64
	EncryptedSessionURI []byte
	LastError           string
	CreatedAt           time.Time
}

// BatchCancelJobs transitions eligible non-terminal jobs to Cancelled in a single transaction.
func (s *SQLiteStore) BatchCancelJobs(ctx context.Context, ids []transfer.JobID) error {
	if len(ids) == 0 {
		return nil
	}
	now := time.Now().UTC().UnixNano()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			UPDATE jobs
			SET state = ?, error_category = '', sanitized_error = '', updated_at = ?
			WHERE id = ? AND state NOT IN ('Completed', 'Cancelled');
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range ids {
			if _, err := stmt.ExecContext(ctx, string(transfer.StateCancelled), now, string(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// CommitRemovalWithIntents atomically records cleanup intents and deletes the job rows.
// When deleting job rows, it rechecks replace_journals inside the same write transaction so
// unresolved recovery evidence can never be orphaned or deleted.
func (s *SQLiteStore) CommitRemovalWithIntents(ctx context.Context, ids []transfer.JobID, intents []CleanupIntent) error {
	if len(ids) == 0 && len(intents) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if len(ids) > 0 {
			if err := checkNoUnresolvedReplaceJournalsTx(ctx, tx, ids); err != nil {
				return err
			}
		}
		if len(intents) > 0 {
			ins, err := tx.PrepareContext(ctx, `
				INSERT OR REPLACE INTO cleanup_intents (
					job_id, account_id, part_path, part_identity, part_size, part_mod_time, encrypted_session_uri, last_error, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
			`)
			if err != nil {
				return err
			}
			defer ins.Close()
			for _, in := range intents {
				created := in.CreatedAt
				if created.IsZero() {
					created = time.Now().UTC()
				}
				if _, err := ins.ExecContext(ctx,
					string(in.JobID), in.AccountID, in.PartPath, in.PartIdentity, in.PartSize, in.PartModTime,
					in.EncryptedSessionURI, in.LastError, created.UnixNano(),
				); err != nil {
					return err
				}
			}
		}
		if len(ids) > 0 {
			del, err := tx.PrepareContext(ctx, `DELETE FROM jobs WHERE id = ?;`)
			if err != nil {
				return err
			}
			defer del.Close()
			for _, id := range ids {
				if _, err := del.ExecContext(ctx, string(id)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ListCleanupIntents returns all pending cleanup intents ordered by creation time.
func (s *SQLiteStore) ListCleanupIntents(ctx context.Context) ([]CleanupIntent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT job_id, account_id, part_path, part_identity, part_size, part_mod_time, encrypted_session_uri, last_error, created_at
		FROM cleanup_intents
		ORDER BY created_at ASC, job_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CleanupIntent
	for rows.Next() {
		var in CleanupIntent
		var id string
		var created int64
		if err := rows.Scan(&id, &in.AccountID, &in.PartPath, &in.PartIdentity, &in.PartSize, &in.PartModTime, &in.EncryptedSessionURI, &in.LastError, &created); err != nil {
			return nil, err
		}
		in.JobID = transfer.JobID(id)
		in.CreatedAt = time.Unix(0, created).UTC()
		out = append(out, in)
	}
	return out, rows.Err()
}

// UpdateCleanupIntent updates remaining pending work and error state for an existing cleanup intent.
func (s *SQLiteStore) UpdateCleanupIntent(ctx context.Context, in CleanupIntent) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE cleanup_intents
		SET account_id = ?, part_path = ?, part_identity = ?, part_size = ?, part_mod_time = ?, encrypted_session_uri = ?, last_error = ?
		WHERE job_id = ?;
	`, in.AccountID, in.PartPath, in.PartIdentity, in.PartSize, in.PartModTime, in.EncryptedSessionURI, in.LastError, string(in.JobID))
	return err
}

// DeleteCleanupIntent removes a resolved cleanup intent.
func (s *SQLiteStore) DeleteCleanupIntent(ctx context.Context, jobID transfer.JobID) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM cleanup_intents WHERE job_id = ?;`, string(jobID))
	return err
}

// SaveReplaceJournal durably persists or updates a conditional-replacement journal row.
func (s *SQLiteStore) SaveReplaceJournal(ctx context.Context, j transfer.ReplaceJournal) error {
	now := time.Now().UTC()
	created := j.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := j.UpdatedAt
	if updated.IsZero() {
		updated = now
	}
	phase := j.Phase
	if phase == "" {
		phase = transfer.ReplacePhaseIntent
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO replace_journals (
			job_id, canonical_target, target_path, backup_path,
			orig_identity, orig_size, orig_mod_time,
			part_path, part_identity, verified_digest, verified_size,
			phase, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`,
		string(j.JobID), j.CanonicalTarget, j.TargetPath, j.BackupPath,
		j.OrigIdentity, j.OrigSize, j.OrigModTime,
		j.PartPath, j.PartIdentity, j.VerifiedDigest, j.VerifiedSize,
		phase, j.LastError, created.UnixNano(), updated.UnixNano(),
	)
	return err
}

// GetReplaceJournal returns the replace journal for jobID, or ErrNotFound if absent.
func (s *SQLiteStore) GetReplaceJournal(ctx context.Context, jobID transfer.JobID) (*transfer.ReplaceJournal, error) {
	var j transfer.ReplaceJournal
	var id string
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `
		SELECT job_id, canonical_target, target_path, backup_path,
		       orig_identity, orig_size, orig_mod_time,
		       part_path, part_identity, verified_digest, verified_size,
		       phase, last_error, created_at, updated_at
		FROM replace_journals
		WHERE job_id = ?;
	`, string(jobID)).Scan(
		&id, &j.CanonicalTarget, &j.TargetPath, &j.BackupPath,
		&j.OrigIdentity, &j.OrigSize, &j.OrigModTime,
		&j.PartPath, &j.PartIdentity, &j.VerifiedDigest, &j.VerifiedSize,
		&j.Phase, &j.LastError, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.JobID = transfer.JobID(id)
	j.CreatedAt = time.Unix(0, created).UTC()
	j.UpdatedAt = time.Unix(0, updated).UTC()
	return &j, nil
}

// ListReplaceJournals returns all unresolved replacement journals ordered by creation time.
func (s *SQLiteStore) ListReplaceJournals(ctx context.Context) ([]transfer.ReplaceJournal, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT job_id, canonical_target, target_path, backup_path,
		       orig_identity, orig_size, orig_mod_time,
		       part_path, part_identity, verified_digest, verified_size,
		       phase, last_error, created_at, updated_at
		FROM replace_journals
		ORDER BY created_at ASC, job_id ASC;
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []transfer.ReplaceJournal
	for rows.Next() {
		var j transfer.ReplaceJournal
		var id string
		var created, updated int64
		if err := rows.Scan(
			&id, &j.CanonicalTarget, &j.TargetPath, &j.BackupPath,
			&j.OrigIdentity, &j.OrigSize, &j.OrigModTime,
			&j.PartPath, &j.PartIdentity, &j.VerifiedDigest, &j.VerifiedSize,
			&j.Phase, &j.LastError, &created, &updated,
		); err != nil {
			return nil, err
		}
		j.JobID = transfer.JobID(id)
		j.CreatedAt = time.Unix(0, created).UTC()
		j.UpdatedAt = time.Unix(0, updated).UTC()
		out = append(out, j)
	}
	return out, rows.Err()
}

// DeleteReplaceJournal deletes a resolved replacement journal row.
func (s *SQLiteStore) DeleteReplaceJournal(ctx context.Context, jobID transfer.JobID) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM replace_journals WHERE job_id = ?;`, string(jobID))
	return err
}

// BatchDeleteJobs deletes multiple jobs in a single SQLite transaction.
func (s *SQLiteStore) BatchDeleteJobs(ctx context.Context, ids []transfer.JobID) error {
	if len(ids) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := checkNoUnresolvedReplaceJournalsTx(ctx, tx, ids); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `DELETE FROM jobs WHERE id = ?;`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range ids {
			if _, err := stmt.ExecContext(ctx, string(id)); err != nil {
				return err
			}
		}
		return nil
	})
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(s rowScanner) (*transfer.Job, error) {
	var j transfer.Job
	var id, dir, state string
	var sessionActive, checkpointAt sql.NullInt64
	var finalIntent int
	var createdAt, updatedAt int64

	err := s.Scan(
		&id, &dir, &j.AccountID, &j.LocalPath, &j.PartPath, &j.LocalFileIdentity,
		&j.RemoteParentID, &j.RemoteFileID, &j.OriginalName, &j.MimeType,
		&j.TotalBytes, &j.ChunkSize, &j.SourceChecksum, &j.RemoteChecksum, &j.RemoteVersion,
		&j.EncryptedSessionURI, &sessionActive, &j.ConfirmedOffset, &state,
		&j.VerificationLevel, &j.VerificationResult, &j.RetryCount, &j.ErrorCategory,
		&j.SanitizedError, &finalIntent, &createdAt, &updatedAt, &checkpointAt, &j.QueueOrder,
	)
	if err != nil {
		return nil, err
	}

	j.ID = transfer.JobID(id)
	j.Direction = transfer.Direction(dir)
	j.State = transfer.State(state)
	j.FinalizationIntent = finalIntent != 0
	j.CreatedAt = time.Unix(0, createdAt).UTC()
	j.UpdatedAt = time.Unix(0, updatedAt).UTC()
	if sessionActive.Valid {
		t := time.Unix(0, sessionActive.Int64).UTC()
		j.SessionLastActiveAt = &t
	}
	if checkpointAt.Valid {
		t := time.Unix(0, checkpointAt.Int64).UTC()
		j.CheckpointAt = &t
	}
	return &j, nil
}

// SwapJobOrder swaps the persisted queue_order of two jobs inside a single transaction.
func (s *SQLiteStore) SwapJobOrder(ctx context.Context, idA, idB transfer.JobID) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var orderA, orderB int64
		err := tx.QueryRowContext(ctx, `SELECT queue_order FROM jobs WHERE id = ?;`, string(idA)).Scan(&orderA)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT queue_order FROM jobs WHERE id = ?;`, string(idB)).Scan(&orderB)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if orderA == orderB {
			orderB = orderA + 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET queue_order = ? WHERE id = ?;`, orderB, string(idA)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET queue_order = ? WHERE id = ?;`, orderA, string(idB))
		return err
	})
}

func toNullUnixNano(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixNano(), Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
