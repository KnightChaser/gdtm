package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
	"github.com/google/uuid"
	"github.com/pkg/browser"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const prefKeyUI = "ui_preferences"

// AppInfo describes the application's bootstrap identity and readiness state.
type AppInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

// AuthStatus describes the current Google Drive connection state.
type AuthStatus struct {
	Connected    bool   `json:"connected"`
	AccountID    string `json:"accountId,omitempty"`
	DisplayEmail string `json:"displayEmail,omitempty"`
}

// DriveListResult wraps paginated Drive folder listings for Wails v2 bindings (single value + error).
type DriveListResult struct {
	Entries       []DriveEntry `json:"entries"`
	NextPageToken string       `json:"nextPageToken"`
}

// HashView formats transient local file hashing progress for the UI.
type HashView struct {
	Phase          string  `json:"phase"`
	ProcessedBytes string  `json:"processedBytes"`
	TotalBytes     string  `json:"totalBytes"`
	PercentText    string  `json:"percentText"`
	PercentValue   float64 `json:"percentValue"`
	FractionText   string  `json:"fractionText"`
	SpeedText      string  `json:"speedText"`
	ETAText        string  `json:"etaText"`
}

// JobView is the UI-safe representation of a transfer job with formatted metrics.
type JobView struct {
	InFlightBytes      int64     `json:"inFlightBytes"`
	ActivityText       string    `json:"activityText"`
	Hash               *HashView `json:"hash,omitempty"`
	Revision           uint64  `json:"revision"`
	AccountResolved    bool    `json:"accountResolved,omitempty"`
	ID                 string  `json:"id"`
	Direction          string  `json:"direction"`
	OriginalName       string  `json:"originalName"`
	LocalPath          string  `json:"localPath"`
	RemoteParentID     string  `json:"remoteParentId,omitempty"`
	RemoteFileID       string  `json:"remoteFileId,omitempty"`
	State              string  `json:"state"`
	TotalBytes         string  `json:"totalBytes"`
	ConfirmedBytes     string  `json:"confirmedBytes"`
	PercentText        string  `json:"percentText"`
	PercentValue       float64 `json:"percentValue"`
	FractionText       string  `json:"fractionText"`
	SpeedText          string  `json:"speedText"`
	ETAText            string  `json:"etaText"`
	ChunkSizeText      string  `json:"chunkSizeText"`
	ChunksText         string  `json:"chunksText"`
	CurrentChunkText   string  `json:"currentChunkText"`
	CheckpointText     string  `json:"checkpointText"`
	RetryCount         int     `json:"retryCount"`
	ErrorCategory      string  `json:"errorCategory,omitempty"`
	SanitizedError     string  `json:"sanitizedError,omitempty"`
	VerificationLevel  string  `json:"verificationLevel,omitempty"`
	VerificationResult string  `json:"verificationResult,omitempty"`
}

// App is the Wails-bound application shell.
type App struct {
	shutdown  sync.Once
	closing   bool
	transfers sync.WaitGroup
	viewMu    sync.Mutex
	revision  uint64
	ctx       context.Context
	emit      func(context.Context, string, ...any)
	mu        sync.Mutex
	cancelMu  sync.Mutex
	store     *checkpoint.SQLiteStore
	protector platform.SecretProtector
	authSvc   *auth.Service
	driveCli  *drive.Client
	manager   *transfer.Manager
	prefs     metrics.Preferences
	initErr   string

	// Production uses driveCli. A destination fault can wrap just the range writer.
	downloadClient transfer.DownloadDriveClient
}

// NewApp creates a new App instance.
func NewApp() *App {
	return &App{
		emit:      wailsRuntime.EventsEmit,
		protector: platform.NewDPAPIProtector(),
		prefs:     metrics.DefaultPreferences(),
	}
}

func Startup(a *App, ctx context.Context) {
	a.ctx = ctx
	dataDir, err := platform.AppDataDir()
	if err != nil {
		a.initErr = err.Error()
		return
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		a.initErr = err.Error()
		return
	}
	if err := a.initWithDBPath(ctx, filepath.Join(dataDir, "gdtm.db")); err != nil {
		a.initErr = err.Error()
	}
}

// initWithDBPath initializes the SQLite store, services, and transfer manager.
func (a *App) initWithDBPath(ctx context.Context, dbPath string) error {
	store, err := checkpoint.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	if err := store.Migrate(ctx); err != nil {
		_ = store.Close()
		return err
	}
	if _, err := store.RecoverInterruptedJobs(ctx); err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err, store.Close())
	}

	a.mu.Lock()
	a.store = store
	a.authSvc = auth.NewService(store, a.protector)
	a.driveCli = drive.NewClient(a.authSvc)
	a.downloadClient = a.driveCli
	if raw, err := store.GetPreference(ctx, prefKeyUI); err == nil {
		var loaded metrics.Preferences
		if json.Unmarshal([]byte(raw), &loaded) == nil && loaded.Validate() == nil {
			a.prefs = loaded
		}
	}
	a.manager = transfer.NewPersistentManager(store, a.authSvc.ValidateAccount, a.runJob, a.publishTransfer)
	a.mu.Unlock()
	return nil
}

// Register bridge calls before touching the transfer store. No new Add
// can race Wait once shutdown closes admission under mu.
func (a *App) beginTransfer() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		return false
	}
	a.transfers.Add(1)
	return true
}

func Shutdown(a *App, _ context.Context) {
	a.shutdown.Do(func() {
		a.mu.Lock()
		a.closing = true
		mgr, store := a.manager, a.store
		a.mu.Unlock()
		if mgr != nil {
			mgr.Shutdown()
		}
		a.transfers.Wait()
		if store != nil {
			if err := store.Close(); err != nil {
				log.Printf("Failed to close transfer database: %v", err)
			}
		}
	})
}

// HealthCheck returns a simple readiness string.
func (a *App) HealthCheck() string {
	if a.initErr != "" {
		return "error: " + a.initErr
	}
	return "ready"
}

// AppInfo returns basic application metadata.
func (a *App) AppInfo() AppInfo {
	return AppInfo{
		Name:    "gdtm — Google Drive Transfer Manager",
		Version: "0.1.0",
		Status:  a.HealthCheck(),
	}
}

// GetAuthStatus returns the current Google Drive connection state.
func (a *App) GetAuthStatus() AuthStatus {
	if a.authSvc == nil {
		return AuthStatus{}
	}
	acct, err := a.authSvc.CurrentAccount(context.Background())
	if err != nil || acct == nil {
		return AuthStatus{}
	}
	return AuthStatus{
		Connected:    true,
		AccountID:    acct.ID,
		DisplayEmail: acct.DisplayEmail,
	}
}

// ImportOAuthClientJSON validates and stores the user's Desktop OAuth client JSON.
func (a *App) ImportOAuthClientJSON(rawJSON string) error {
	if a.authSvc == nil {
		return errors.New("application store not initialized")
	}
	_, err := a.authSvc.ImportClientConfig(context.Background(), []byte(rawJSON))
	return err
}

// SignIn launches the system browser OAuth PKCE flow.
func (a *App) SignIn() (AuthStatus, error) {
	if a.authSvc == nil || a.driveCli == nil {
		return AuthStatus{}, errors.New("application store not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	acct, err := a.authSvc.SignIn(ctx, func(_ context.Context, authURL string) error {
		return browser.OpenURL(authURL)
	}, a.driveCli)
	if err != nil {
		return AuthStatus{}, err
	}
	return AuthStatus{
		Connected:    true,
		AccountID:    acct.ID,
		DisplayEmail: acct.DisplayEmail,
	}, nil
}

// Disconnect clears stored OAuth tokens while preserving job checkpoints.
func (a *App) Disconnect() error {
	if a.authSvc == nil {
		return nil
	}
	return a.authSvc.Disconnect(context.Background())
}

// ListDriveFolder lists children of parentID ("root" for My Drive).
func (a *App) ListDriveFolder(parentID string, pageToken string) (DriveListResult, error) {
	if a.driveCli == nil {
		return DriveListResult{}, errors.New("drive client not initialized")
	}
	entries, next, err := a.driveCli.ListChildren(context.Background(), parentID, pageToken)
	if err != nil {
		return DriveListResult{}, err
	}
	views := make([]DriveEntry, len(entries))
	for i, entry := range entries {
		views[i] = driveEntryView(entry)
	}
	return DriveListResult{Entries: views, NextPageToken: next}, nil
}

// CreateDriveFolder creates a folder under parentID.
func (a *App) CreateDriveFolder(parentID, name string) (*DriveEntry, error) {
	if a.driveCli == nil {
		return nil, errors.New("drive client not initialized")
	}
	entry, err := a.driveCli.CreateFolder(context.Background(), parentID, name)
	if err != nil {
		return nil, err
	}
	view := driveEntryView(*entry)
	return &view, nil
}

// PickLocalFiles opens the native multi-file picker.
func (a *App) PickLocalFiles() ([]string, error) {
	if a.ctx == nil {
		return nil, errors.New("no window context")
	}
	return wailsRuntime.OpenMultipleFilesDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select files to upload",
	})
}

// PickLocalDirectory opens the native folder picker.
func (a *App) PickLocalDirectory() (string, error) {
	if a.ctx == nil {
		return "", errors.New("no window context")
	}
	return wailsRuntime.OpenDirectoryDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select destination folder",
	})
}

// EnqueueUpload queues a local file for upload to remoteParentID.
func (a *App) EnqueueUpload(localPath, remoteParentID string) (JobView, error) {
	if !a.beginTransfer() {
		return JobView{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return JobView{}, errors.New("transfer manager not initialized")
	}
	acct, err := a.authSvc.CurrentAccount(context.Background())
	if err != nil {
		return JobView{}, err
	}
	info, err := os.Stat(localPath)
	if err != nil {
		return JobView{}, err
	}
	if info.IsDir() {
		return JobView{}, errors.New("directory upload is not supported in MVP; select files")
	}
	if remoteParentID == "" {
		remoteParentID = "root"
	}

	a.mu.Lock()
	chunkSize := a.prefs.ChunkSizeBytes
	a.mu.Unlock()

	now := time.Now().UTC()
	job := &transfer.Job{
		ID:                transfer.JobID(uuid.NewString()),
		Direction:         transfer.DirectionUpload,
		AccountID:         acct.ID,
		LocalPath:         localPath,
		LocalFileIdentity: info.ModTime().UTC().Format(time.RFC3339Nano),
		RemoteParentID:    remoteParentID,
		OriginalName:      filepath.Base(localPath),
		MimeType:          "application/octet-stream",
		TotalBytes:        info.Size(),
		ChunkSize:         chunkSize,
		State:             transfer.StateQueued,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := a.manager.EnqueueWithCommit(job, func() error {
		return a.store.CreateJob(context.Background(), job)
	}); err != nil {
		return JobView{}, err
	}
	return a.toJobView(job), nil
}

// EnqueueDownload queues a remote Drive file for download into destDir.
func (a *App) EnqueueDownload(remoteFileID, destDir string) (JobView, error) {
	if !a.beginTransfer() {
		return JobView{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil || a.manager == nil {
		return JobView{}, errors.New("transfer manager not initialized")
	}
	acct, err := a.authSvc.CurrentAccount(context.Background())
	if err != nil {
		return JobView{}, err
	}
	meta, err := a.driveCli.GetFileMetadata(context.Background(), remoteFileID)
	if err != nil {
		return JobView{}, err
	}
	if meta.UnsupportedReason != "" {
		return JobView{}, errors.New(meta.UnsupportedReason)
	}
	targetPath, err := platform.SafeTargetPath(destDir, meta.Name)
	if err != nil {
		return JobView{}, err
	}

	a.mu.Lock()
	chunkSize := a.prefs.ChunkSizeBytes
	a.mu.Unlock()

	id := transfer.JobID(uuid.NewString())
	now := time.Now().UTC()
	job := &transfer.Job{
		ID:             id,
		Direction:      transfer.DirectionDownload,
		AccountID:      acct.ID,
		LocalPath:      targetPath,
		PartPath:       platform.PartFilePath(targetPath, string(id)),
		RemoteFileID:   meta.ID,
		RemoteVersion:  meta.Version,
		RemoteChecksum: transfer.RemoteDigest(meta),
		OriginalName:   meta.Name,
		MimeType:       meta.MimeType,
		TotalBytes:     meta.Size,
		ChunkSize:      chunkSize,
		State:          transfer.StateQueued,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := a.manager.EnqueueWithCommit(job, func() error {
		return a.store.CreateJob(context.Background(), job)
	}); err != nil {
		return JobView{}, err
	}
	return a.toJobView(job), nil
}

// ListJobs returns all persisted jobs formatted with current preferences.
func (a *App) ListJobs() ([]JobView, error) {
	if !a.beginTransfer() {
		return nil, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()

	if a.store == nil {
		return nil, nil
	}
	a.viewMu.Lock()
	defer a.viewMu.Unlock()
	jobs, err := a.store.ListJobs(context.Background())
	if err != nil {
		return nil, err
	}
	views := make([]JobView, 0, len(jobs))
	for _, j := range jobs {
		views = append(views, a.versionedView(j, a.activityFor(j)))
	}
	return views, nil
}

type transferCommand func(context.Context, transfer.JobID) error

func (a *App) runCommand(id string, command transferCommand) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.manager == nil || a.store == nil {
		return errors.New("transfer manager not initialized")
	}
	return command(context.Background(), transfer.JobID(id))
}

func (a *App) PauseJob(id string) error { return a.runCommand(id, a.manager.Pause) }

func (a *App) ResumeJob(id string) error { return a.runCommand(id, a.manager.Resume) }

// RestartExpiredUpload authorizes a new session for the same Drive ID.
func (a *App) RestartExpiredUpload(id string) error {
	return a.runCommand(id, a.manager.RestartExpiredUpload)
}

// AcknowledgeUnverified requests revalidation before accepting a missing checksum.
func (a *App) AcknowledgeUnverified(id string) error {
	return a.runCommand(id, a.manager.AcknowledgeUnverified)
}

func (a *App) CancelJob(id string) error {
	return a.runCommand(id, func(ctx context.Context, id transfer.JobID) error {
		a.cancelMu.Lock()
		defer a.cancelMu.Unlock()
		_, err := a.cancelAndClean(ctx, id)
		return err
	})
}

// Both callers hold cancelMu until all checkpoint writes have finished.
// Cancelled can be visible to the UI while the remote DELETE is in flight.
func (a *App) cancelAndClean(ctx context.Context, id transfer.JobID) (*transfer.Job, error) {
	if err := a.manager.Cancel(ctx, id); err != nil {
		return nil, err
	}
	job, err := a.store.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return job, a.abortIncomplete(ctx, job)
}

func (a *App) abortIncomplete(ctx context.Context, job *transfer.Job) error {
	if job.Direction != transfer.DirectionUpload || job.State != transfer.StateCancelled || len(job.EncryptedSessionURI) == 0 {
		return nil
	}
	rawURI, err := a.protector.Unprotect(job.EncryptedSessionURI)
	if err != nil {
		return errors.New("job cancelled; session cleanup unavailable")
	}
	abortCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err = a.driveCli.AbortUploadSession(abortCtx, string(rawURI)); err != nil {
		return errors.New("job cancelled; remote cleanup failed")
	}
	// Clear only after successful cleanup so a failed abort remains retryable.
	if err = a.store.SaveEncryptedSessionURI(ctx, job.ID, nil, time.Now().UTC()); err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err)
	}
	return nil
}

// RemoveJob preserves the original upload source and completed downloads.
func (a *App) RemoveJob(id string) error {
	return a.runCommand(id, a.removeJob)
}

func (a *App) removeJob(ctx context.Context, id transfer.JobID) error {
	a.cancelMu.Lock()
	defer a.cancelMu.Unlock()
	job, err := a.cancelAndClean(ctx, id)
	if err != nil {
		return err
	}
	if job.Direction == transfer.DirectionDownload && job.State != transfer.StateCompleted && job.PartPath != "" {
		if err := os.Remove(job.PartPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return a.manager.RemoveWithCommit(ctx, id, func() error {
		return a.store.DeleteJob(ctx, id)
	})
}

// GetPreferences returns the current user preferences.
func (a *App) GetPreferences() metrics.Preferences {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prefs
}

// SavePreferences validates and persists user preferences.
func (a *App) SavePreferences(p metrics.Preferences) error {
	if err := p.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if a.store != nil {
		if err := a.store.SetPreference(context.Background(), prefKeyUI, string(raw)); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.prefs = p
	a.mu.Unlock()
	return nil
}

// workerStore delegates checkpoint data to SQLite and lifecycle decisions to Manager.
type workerStore struct {
	*checkpoint.SQLiteStore
	manager       *transfer.Manager
	checkpointErr error
	onProgress    func(int64)
}

// A rejected checkpoint must prevent subsequent completion, including
// engine paths that currently discard a persistence error.
func (s *workerStore) UpdateConfirmedOffset(ctx context.Context, id transfer.JobID, n int64, at time.Time) error {
	if err := s.SQLiteStore.UpdateConfirmedOffset(ctx, id, n, at); err != nil {
		s.checkpointErr = errors.Join(transfer.ErrRecoveryRequired, err)
		return s.checkpointErr
	}
	if s.onProgress != nil {
		s.onProgress(n)
	}
	return nil
}

func (s *workerStore) UpdateJobState(ctx context.Context, id transfer.JobID, to transfer.State, category, message string) error {
	if s.checkpointErr != nil {
		return s.checkpointErr
	}
	return s.manager.Transition(ctx, id, to, category, message)
}

func (a *App) runJob(ctx context.Context, job *transfer.Job, onProgress func(int64)) error {
	store := &workerStore{SQLiteStore: a.store, manager: a.manager, onProgress: onProgress}
	if err := a.authSvc.ValidateAccount(ctx, job.AccountID); err != nil {
		if writeErr := store.UpdateJobState(ctx, job.ID, transfer.StateActionRequired, transfer.CategoryAccountMismatch, "sign in to the original account"); writeErr != nil {
			return writeErr
		}
		return err
	}
	if job.Direction == transfer.DirectionUpload {
		f, err := os.Open(job.LocalPath)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		up := transfer.NewUploader(store, a.driveCli, a.protector)
		_, err = up.RunUpload(ctx, job.ID, fileSource{f: f, size: info.Size(), initial: info, queued: job.LocalFileIdentity})
		return errors.Join(err, store.checkpointErr)
	}
	dl := transfer.NewDownloader(store, a.downloadClient)
	return dl.RunDownload(ctx, job.ID, false)
}

func (s fileSource) Validate() error {
	current, err := os.Stat(s.f.Name())
	if err != nil {
		return err
	}
	if !os.SameFile(s.initial, current) || current.Size() != s.size || !current.ModTime().Equal(s.initial.ModTime()) ||
		(s.queued != "" && current.ModTime().UTC().Format(time.RFC3339Nano) != s.queued) {
		return errors.New("source path or modification time changed")
	}
	return nil
}

type fileSource struct {
	initial os.FileInfo
	queued  string
	f       *os.File
	size    int64
}

func (s fileSource) ReadAt(p []byte, off int64) (int, error) { return s.f.ReadAt(p, off) }
func (s fileSource) Size() int64                             { return s.size }

func (a *App) toJobView(j *transfer.Job) JobView {
	return a.formatJob(j, a.activityFor(j))
}

func (a *App) formatJob(j *transfer.Job, live transfer.Activity) JobView {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()

	completed := j.State == transfer.StateCompleted
	cpText := "—"
	if j.CheckpointAt != nil {
		cpText = j.CheckpointAt.Local().Format("15:04:05")
	}

	var hashView *HashView
	if live.Hash != nil {
		h := live.Hash
		speedText := "—"
		etaText := "—"
		if h.BytesPerSec > 0 {
			speedText = metrics.FormatSpeed(h.BytesPerSec, p.SpeedUnit, p.SpeedPrecision)
			etaText = metrics.FormatETA(h.TotalBytes-h.ProcessedBytes, h.BytesPerSec, p.ETAFormat)
		}
		doneHash := h.TotalBytes > 0 && h.ProcessedBytes >= h.TotalBytes
		hashView = &HashView{
			Phase:          string(h.Phase),
			ProcessedBytes: fmt.Sprintf("%d", h.ProcessedBytes),
			TotalBytes:     fmt.Sprintf("%d", h.TotalBytes),
			PercentText:    metrics.FormatPercent(h.ProcessedBytes, h.TotalBytes, doneHash, p.PercentPrecision),
			PercentValue:   metrics.PercentValue(h.ProcessedBytes, h.TotalBytes, doneHash, p.PercentPrecision),
			FractionText:   metrics.FormatFraction(h.ProcessedBytes, h.TotalBytes, p.UnitSystem, p.BytePrecision),
			SpeedText:      speedText,
			ETAText:        etaText,
		}
	}

	return JobView{
		ID:                 string(j.ID),
		Direction:          string(j.Direction),
		OriginalName:       j.OriginalName,
		LocalPath:          j.LocalPath,
		RemoteParentID:     j.RemoteParentID,
		RemoteFileID:       j.RemoteFileID,
		State:              string(j.State),
		TotalBytes:         fmt.Sprintf("%d", j.TotalBytes),
		ConfirmedBytes:     fmt.Sprintf("%d", j.ConfirmedOffset),
		PercentText:        metrics.FormatPercent(j.ConfirmedOffset, j.TotalBytes, completed, p.PercentPrecision),
		PercentValue:       metrics.PercentValue(j.ConfirmedOffset, j.TotalBytes, completed, p.PercentPrecision),
		InFlightBytes:      live.InFlightBytes,
		ActivityText:       metrics.FormatSize(live.InFlightBytes, p.UnitSystem, p.BytePrecision),
		Hash:               hashView,
		FractionText:       metrics.FormatFraction(j.ConfirmedOffset, j.TotalBytes, p.UnitSystem, p.BytePrecision),
		SpeedText:          metrics.FormatSpeed(live.LocalBPS, p.SpeedUnit, p.SpeedPrecision),
		ETAText:            metrics.FormatETA(j.TotalBytes-j.ConfirmedOffset, live.UsefulBPS, p.ETAFormat),
		ChunkSizeText:      metrics.FormatSize(j.ChunkSize, p.UnitSystem, 0),
		ChunksText:         fmt.Sprintf("%d / %d", metrics.CompletedChunks(j.ConfirmedOffset, j.TotalBytes, j.ChunkSize), metrics.TotalChunks(j.TotalBytes, j.ChunkSize)),
		CurrentChunkText:   metrics.CurrentChunk(j.ConfirmedOffset, j.TotalBytes, j.ChunkSize, completed),
		CheckpointText:     cpText,
		RetryCount:         j.RetryCount,
		ErrorCategory:      j.ErrorCategory,
		SanitizedError:     integrity.Redact(j.SanitizedError),
		VerificationLevel:  j.VerificationLevel,
		VerificationResult: j.VerificationResult,
	}
}
