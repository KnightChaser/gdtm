package app

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KnightChaser/gdtm/internal/auth"
	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/drive"
	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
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

// RecoveryStatus describes the current durable recovery obligations across
// unresolved replace journals and pending cleanup intents.
type RecoveryStatus struct {
	PendingCount int    `json:"pendingCount"`
	Unknown      bool   `json:"unknown,omitempty"`
	Reason       string `json:"reason,omitempty"`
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

// App is the Wails-bound application shell.
type App struct {
	shutdown    sync.Once
	closing     bool
	resetting   bool
	unavailable bool
	resetDone   chan struct{}
	instanceGen uint64
	opCtx       context.Context
	opCancel    context.CancelFunc
	transfers   sync.WaitGroup
	viewMu    sync.Mutex
	revision  uint64
	ctx       context.Context
	emit      func(context.Context, string, ...any)
	mu        sync.Mutex
	cancelMu  sync.Mutex
	controlMu sync.Mutex
	paths     *pathRegistry
	store     *checkpoint.SQLiteStore
	protector platform.SecretProtector
	authSvc   *auth.Service
	driveCli  *drive.Client
	cooldown  *transfer.CooldownGate
	reqBudget *transfer.RequestBudget
	onQueueComplete func(title string, playSound bool)
	onQueueDrain    func(summary transfer.QueueDrainSummary, title string, playSound bool)
	lastNotifiedGen uint64
	manager   *transfer.Manager
	prefs          metrics.Preferences
	dataDir          string
	notifiedFailed   map[transfer.JobID]bool
	windowTitle      string
	stats            persistedStats
	countedCompleted        map[transfer.JobID]bool
	pendingReplaceApprovals map[string]replaceConsent
	batchReplaceApprovals   map[string]*batchApprovalScope
	replaceJobs             map[transfer.JobID]replaceConsent
	onDownloadFinalizeStep  func(id transfer.JobID, step string)
	onPreflightStep         func(step string)
	onClearStep             func(step string)
	closeStoreFn            func(*checkpoint.SQLiteStore) error
	reinitDBFn              func(ctx context.Context, dbPath string) error
	initErr               string
	pendingCleanupCount   int
	pendingCleanupUnknown bool
	pendingCleanupErr     string

	// Production uses driveCli. A destination fault can wrap just the range writer.
	downloadClient  transfer.DownloadDriveClient
	checkDestSpace  func(destDir string, needed int64) error
	statPart                func(string) (os.FileInfo, error)
	getJobLookup            func(context.Context, transfer.JobID) (*transfer.Job, error)
	updateJobStateFn        func(context.Context, transfer.JobID, transfer.State, string, string) error
	getReplaceJournalLookup func(context.Context, transfer.JobID) (*transfer.ReplaceJournal, error)
	listReplaceJournalsFn   func(context.Context) ([]transfer.ReplaceJournal, error)
	listCleanupIntentsFn    func(context.Context) ([]checkpoint.CleanupIntent, error)
	onBeforeRemoveCommit    func()
	uploadLimiter        *transfer.BandwidthLimiter
	downloadLimiter *transfer.BandwidthLimiter
}

type replaceConsent struct {
	TargetPath   string
	Identity     platform.TargetIdentity
	RemoteFileID string
	Operation    string // "single_replace" or "batch_replace"
	InstanceGen  uint64
	BatchID      string
	CreatedAt    time.Time
}

type batchApprovalScope struct {
	BatchID     string
	DestDir     string
	InstanceGen uint64
	CreatedAt   time.Time
	ExpiresAt   time.Time
	Tokens      map[string]replaceConsent
}

// NewApp creates a new App instance.
func NewApp() *App {
	return &App{
		emit:            wailsRuntime.EventsEmit,
		protector:       platform.NewDPAPIProtector(),
		prefs:           metrics.DefaultPreferences(),
		windowTitle:     "gdtm — Google Drive Transfer Manager",
		checkDestSpace:  platform.CheckDestinationSpace,
		uploadLimiter:   transfer.NewBandwidthLimiter(0),
		downloadLimiter: transfer.NewBandwidthLimiter(0),
	}
}

func (a *App) setInitErr(msg string) {
	a.mu.Lock()
	a.initErr = msg
	a.mu.Unlock()
}

func Startup(a *App, ctx context.Context) {
	a.ctx = ctx
	dataDir, err := platform.AppDataDir()
	if err != nil {
		a.setInitErr(err.Error())
		return
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		a.setInitErr(err.Error())
		return
	}
	if err := a.initWithDBPath(ctx, filepath.Join(dataDir, "gdtm.db")); err != nil {
		a.setInitErr(err.Error())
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
	paths := newPathRegistry()
	// Reconcile any interrupted conditional-replacement journals BEFORE RecoverInterruptedJobs
	// so jobs still in Verifying can transition legally to Completed or ActionRequired.
	rjErr := a.reconcileReplaceJournals(ctx, store, paths)
	if rjErr != nil {
		log.Printf("Startup replace journal reconciliation reported issues: %v", rjErr)
	}
	if _, err := store.RecoverInterruptedJobs(ctx); err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err, store.Close())
	}

	jobs, err := store.ListJobs(ctx)
	if err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err, store.Close())
	}
	pendingIntents, err := store.ListCleanupIntents(ctx)
	if err != nil {
		return errors.Join(transfer.ErrRecoveryRequired, err, store.Close())
	}

	a.mu.Lock()
	a.instanceGen++
	if a.opCancel != nil {
		a.opCancel()
	}
	parentCtx := ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	a.opCtx, a.opCancel = context.WithCancel(parentCtx)
	a.dataDir = filepath.Dir(dbPath)
	a.store = store
	a.authSvc = auth.NewService(store, a.protector)
	a.driveCli = drive.NewClient(a.authSvc)
	a.downloadClient = a.driveCli
	a.paths = paths
	a.pendingReplaceApprovals = nil
	a.batchReplaceApprovals = nil
	a.replaceJobs = nil
	a.notifiedFailed = nil
	a.lastNotifiedGen = 0
	a.pendingCleanupCount = 0
	a.pendingCleanupUnknown = false
	a.pendingCleanupErr = ""
	a.prefs = metrics.DefaultPreferences()
	a.stats = persistedStats{}
	a.countedCompleted = nil
	a.paths.RebuildFromJobs(jobs)
	var ownedIntents []checkpoint.CleanupIntent
	var quarantinedIntents []checkpoint.CleanupIntent
	for _, in := range pendingIntents {
		if in.PartPath != "" {
			if err := a.paths.ReserveDownload(in.JobID, "", in.PartPath); err != nil {
				reason := "startup cleanup conflict: part path is owned by another unfinished transfer"
				a.paths.RecordConflict(in.JobID, reason)
				if owner := a.paths.OwnerOf(in.PartPath); owner != "" && owner != in.JobID {
					a.paths.RecordConflict(owner, "startup path conflict with pending cleanup intent "+string(in.JobID))
				}
				in.LastError = reason
				quarantinedIntents = append(quarantinedIntents, in)
				continue
			}
		}
		ownedIntents = append(ownedIntents, in)
	}
	a.cooldown = transfer.NewCooldownGate()
	a.reqBudget = transfer.NewRequestBudget(transfer.DefaultRequestBudgetUnits, transfer.RequestBudgetWindow)
	a.driveCli.BeforeRequest = func(reqCtx context.Context, op string, cost int) error {
		a.mu.Lock()
		baseDelay := time.Duration(a.prefs.RetryBaseSeconds) * time.Second
		a.mu.Unlock()
		if baseDelay <= 0 {
			baseDelay = time.Second
		}
		return a.reqBudget.AcquireWithCooldown(reqCtx, cost, a.cooldown, baseDelay)
	}
	a.driveCli.OnRateLimit = func(retryAfter time.Duration) {
		a.mu.Lock()
		baseDelay := time.Duration(a.prefs.RetryBaseSeconds) * time.Second
		a.mu.Unlock()
		if baseDelay <= 0 {
			baseDelay = time.Second
		}
		cd := baseDelay
		if retryAfter > cd {
			cd = retryAfter
		}
		a.cooldown.RecordRateLimit(cd)
	}
	if raw, err := store.GetPreference(ctx, prefKeyUI); err == nil {
		loaded := metrics.DefaultPreferences()
		if json.Unmarshal([]byte(raw), &loaded) == nil && loaded.Validate() == nil {
			a.prefs = loaded
		}
	}
	a.manager = transfer.NewPersistentManager(store, a.authSvc.ValidateAccount, a.runJob, a.publishTransfer)
	a.manager.SetOnTerminal(a.handleJobTerminal)
	a.manager.SetOnQueueDrain(a.handleQueueDrain)
	a.manager.SetConcurrency(a.prefs.MaxConcurrentFiles, a.prefs.ParallelFileMaxBytes())
	a.mu.Unlock()
	for _, q := range quarantinedIntents {
		_ = store.UpdateCleanupIntent(ctx, q)
	}
	var replayErr error
	if len(ownedIntents) > 0 {
		replayErr = a.processCleanupIntents(ctx, ownedIntents)
	}
	status := a.refreshRecoveryStatus(ctx, store, errors.Join(rjErr, replayErr))
	if status.PendingCount > 0 || status.Unknown {
		log.Printf("Startup recovery status: pending=%d unknown=%t reason=%s", status.PendingCount, status.Unknown, status.Reason)
	}
	a.applyBandwidthLimits(a.prefs)
	a.loadOrSeedStats(ctx, store)
	return nil
}

// Register bridge calls before touching the transfer store. No new Add
// can race Wait once shutdown or reset closes admission under mu.
func (a *App) beginTransfer() bool {
	_, ok := a.beginTransferContext()
	return ok
}

// beginTransferContext registers a bridge call and returns the live instance's
// cancellable operation context atomically under a.mu.
func (a *App) beginTransferContext() (context.Context, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing || a.resetting || a.unavailable {
		return nil, false
	}
	a.transfers.Add(1)
	if a.opCtx == nil {
		parentCtx := a.ctx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		a.opCtx, a.opCancel = context.WithCancel(parentCtx)
	}
	return a.opCtx, true
}

func (a *App) opContext() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.opCtx == nil {
		parentCtx := a.ctx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		a.opCtx, a.opCancel = context.WithCancel(parentCtx)
	}
	return a.opCtx
}

func Shutdown(a *App, _ context.Context) {
	a.shutdown.Do(func() {
		a.mu.Lock()
		a.closing = true
		resetDone := a.resetDone
		opCancel := a.opCancel
		a.mu.Unlock()
		if opCancel != nil {
			opCancel()
		}
		if resetDone != nil {
			<-resetDone
		}
		a.mu.Lock()
		mgr, store, authSvc, opCancel2 := a.manager, a.store, a.authSvc, a.opCancel
		a.mu.Unlock()
		if opCancel2 != nil {
			opCancel2()
		}
		if mgr != nil {
			mgr.Shutdown()
		}
		a.transfers.Wait()
		a.mu.Lock()
		a.pendingReplaceApprovals = nil
		a.batchReplaceApprovals = nil
		a.mu.Unlock()
		if authSvc != nil {
			authSvc.Close()
		}
		if store != nil {
			if err := store.Close(); err != nil {
				log.Printf("Failed to close transfer database: %v", err)
			}
		}
	})
}

// HealthCheck returns a simple readiness string from a synchronized snapshot of initErr.
func (a *App) HealthCheck() string {
	a.mu.Lock()
	initErr := a.initErr
	a.mu.Unlock()
	if initErr != "" {
		return "error: " + initErr
	}
	return "ready"
}

// AppInfo returns basic application metadata.
func (a *App) AppInfo() AppInfo {
	return AppInfo{
		Name:    "gdtm — Google Drive Transfer Manager",
		Version: "1.3.0",
		Status:  a.HealthCheck(),
	}
}

// GetRecoveryStatus returns the latest synchronized snapshot of unresolved recovery obligations.
func (a *App) GetRecoveryStatus() RecoveryStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return RecoveryStatus{
		PendingCount: a.pendingCleanupCount,
		Unknown:      a.pendingCleanupUnknown,
		Reason:       a.pendingCleanupErr,
	}
}

// GetAuthStatus returns the current Google Drive connection state.
func (a *App) GetAuthStatus() AuthStatus {
	if !a.beginTransfer() {
		return AuthStatus{}
	}
	defer a.transfers.Done()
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
// Lock ordering across auth/admission boundaries: controlMu -> mu -> authSvc.mu.
func (a *App) ImportOAuthClientJSON(rawJSON string) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.authSvc == nil {
		return errors.New("application store not initialized")
	}
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	a.mu.Lock()
	blocked := a.closing || a.unavailable
	a.mu.Unlock()
	if blocked {
		return transfer.ErrInvalidTransition
	}
	if a.manager != nil && a.manager.HasRunnable() {
		return errors.New("pause or cancel active transfers before changing OAuth configuration")
	}
	_, err := a.authSvc.ImportClientConfig(context.Background(), []byte(rawJSON))
	return err
}

// acceptSignIn atomically validates application lifetime (instanceGen), closing/reset state,
// runnable work, and commits the OAuth result under controlMu -> mu -> authSvc.mu with generation CAS.
func (a *App) acceptSignIn(ctx context.Context, expectedInstance, expectedGen uint64, res *auth.SignInResult) (*auth.Account, error) {
	if res == nil {
		return nil, errors.New("invalid sign-in result")
	}
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	a.mu.Lock()
	blocked := a.closing || a.resetting || a.unavailable
	curInstance := a.instanceGen
	authSvc := a.authSvc
	mgr := a.manager
	if !blocked {
		a.transfers.Add(1)
	}
	a.mu.Unlock()
	if blocked {
		return nil, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if expectedInstance != 0 && curInstance != expectedInstance {
		return nil, auth.ErrStaleSignIn
	}
	if authSvc == nil {
		return nil, errors.New("application store not initialized")
	}
	if mgr != nil && mgr.HasRunnable() {
		return nil, errors.New("active transfers started during sign-in; pause them and retry")
	}
	return authSvc.PublishCredentialsIfGeneration(ctx, expectedGen, res.Token, res.Account)
}

func (a *App) signInWith(ctx context.Context, openBrowser auth.BrowserOpener, userFetcher auth.UserInfoFetcher, beforeAccept func()) (AuthStatus, error) {
	if userFetcher == nil {
		return AuthStatus{}, errors.New("application store not initialized")
	}
	a.controlMu.Lock()
	a.mu.Lock()
	blocked := a.closing || a.resetting || a.unavailable
	startInstance := a.instanceGen
	authSvc := a.authSvc
	mgr := a.manager
	a.mu.Unlock()
	if blocked {
		a.controlMu.Unlock()
		return AuthStatus{}, transfer.ErrInvalidTransition
	}
	if authSvc == nil {
		a.controlMu.Unlock()
		return AuthStatus{}, errors.New("application store not initialized")
	}
	if mgr != nil && mgr.HasRunnable() {
		a.controlMu.Unlock()
		return AuthStatus{}, errors.New("pause or cancel active transfers before signing in")
	}
	startGen := authSvc.AccountGeneration()
	a.controlMu.Unlock()

	res, err := authSvc.Authenticate(ctx, openBrowser, userFetcher)
	if err != nil {
		return AuthStatus{}, err
	}
	if beforeAccept != nil {
		beforeAccept()
	}
	acct, err := a.acceptSignIn(ctx, startInstance, startGen, res)
	if err != nil {
		return AuthStatus{}, err
	}
	return AuthStatus{
		Connected:    true,
		AccountID:    acct.ID,
		DisplayEmail: acct.DisplayEmail,
	}, nil
}

// SignIn launches the system browser OAuth PKCE flow without holding application locks during login.
func (a *App) SignIn() (AuthStatus, error) {
	a.mu.Lock()
	driveCli := a.driveCli
	a.mu.Unlock()
	if driveCli == nil {
		return AuthStatus{}, errors.New("application store not initialized")
	}
	ctx, cancel := context.WithTimeout(a.opContext(), 3*time.Minute)
	defer cancel()
	return a.signInWith(ctx, func(_ context.Context, authURL string) error {
		return browser.OpenURL(authURL)
	}, driveCli, nil)
}

// Disconnect clears stored OAuth tokens while preserving job checkpoints.
func (a *App) Disconnect() error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	a.controlMu.Lock()
	defer a.controlMu.Unlock()
	a.mu.Lock()
	blocked := a.closing || a.unavailable
	a.mu.Unlock()
	if blocked {
		return transfer.ErrInvalidTransition
	}
	if a.manager != nil && a.manager.HasRunnable() {
		return errors.New("pause or cancel active transfers before disconnecting")
	}
	if a.authSvc == nil {
		return nil
	}
	return a.authSvc.Disconnect(context.Background())
}

// ListDriveFolder lists children of parentID ("root" for My Drive).
func (a *App) ListDriveFolder(parentID string, pageToken string) (DriveListResult, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return DriveListResult{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return DriveListResult{}, errors.New("drive client not initialized")
	}
	if pageToken == "" && parentID != "" && parentID != "root" {
		if _, err := a.driveCli.ValidateFolder(opCtx, parentID); err != nil {
			return DriveListResult{}, err
		}
	}
	entries, next, err := a.driveCli.ListChildren(opCtx, parentID, pageToken)
	if err != nil {
		return DriveListResult{}, err
	}
	views := make([]DriveEntry, len(entries))
	for i, entry := range entries {
		views[i] = driveEntryView(entry)
	}
	return DriveListResult{Entries: views, NextPageToken: next}, nil
}

// ValidateDriveFolder verifies that folderID exists, is a folder, and is not in Trash.
func (a *App) ValidateDriveFolder(folderID string) error {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return errors.New("drive client not initialized")
	}
	_, err := a.driveCli.ValidateFolder(opCtx, folderID)
	return err
}

// CreateDriveFolder creates a folder under parentID.
func (a *App) CreateDriveFolder(parentID, name string) (*DriveEntry, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return nil, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return nil, errors.New("drive client not initialized")
	}
	entry, err := a.driveCli.CreateFolder(opCtx, parentID, name)
	if err != nil {
		return nil, err
	}
	view := driveEntryView(*entry)
	return &view, nil
}

// GetDriveThumbnail fetches a single file's thumbnail on demand.
func (a *App) GetDriveThumbnail(fileID string) (drive.ThumbnailResult, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return drive.ThumbnailResult{}, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return drive.ThumbnailResult{}, errors.New("drive client not initialized")
	}
	ctx, cancel := context.WithTimeout(opCtx, 10*time.Second)
	defer cancel()
	return a.driveCli.FetchThumbnail(ctx, fileID)
}

// RenameDriveEntry renames a Drive file or folder.
func (a *App) RenameDriveEntry(fileID, newName string) (*DriveEntry, error) {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return nil, transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return nil, errors.New("drive client not initialized")
	}
	entry, err := a.driveCli.RenameFile(opCtx, fileID, newName)
	if err != nil {
		return nil, err
	}
	view := driveEntryView(*entry)
	return &view, nil
}

// TrashDriveEntry moves a Drive file or folder to Trash.
func (a *App) TrashDriveEntry(fileID string) error {
	opCtx, ok := a.beginTransferContext()
	if !ok {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
	if a.driveCli == nil {
		return errors.New("drive client not initialized")
	}
	return a.driveCli.TrashFile(opCtx, fileID)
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

// GetPreferences returns the current user preferences.
func (a *App) GetPreferences() metrics.Preferences {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prefs
}

// SavePreferences validates and persists user preferences.
func (a *App) SavePreferences(p metrics.Preferences) error {
	if !a.beginTransfer() {
		return transfer.ErrInvalidTransition
	}
	defer a.transfers.Done()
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
	a.applyBandwidthLimits(p)
	if a.manager != nil {
		a.manager.SetConcurrency(p.MaxConcurrentFiles, p.ParallelFileMaxBytes())
	}
	return nil
}

func (a *App) applyBandwidthLimits(p metrics.Preferences) {
	if a.uploadLimiter != nil {
		a.uploadLimiter.SetLimit(p.UploadLimitBPS)
	}
	if a.downloadLimiter != nil {
		a.downloadLimiter.SetLimit(p.DownloadLimitBPS)
	}
}


// OpenDriveFile opens the Google Drive web page for a file or folder in the system browser.
func (a *App) OpenDriveFile(fileID string, isFolder bool) error {
	if fileID == "" {
		return errors.New("fileID must not be empty")
	}
	escaped := url.PathEscape(fileID)
	target := "https://drive.google.com/file/d/" + escaped + "/view"
	if isFolder {
		target = "https://drive.google.com/drive/folders/" + escaped
	}
	return browser.OpenURL(target)
}

// OpenDataFolder opens the local application data directory in the file explorer.
func (a *App) OpenDataFolder() error {
	a.mu.Lock()
	dir := a.dataDir
	a.mu.Unlock()
	if dir == "" {
		var err error
		dir, err = platform.AppDataDir()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return platform.OpenFolder(dir)
}

// ClearLocalData removes the local SQLite database, checkpoints, preferences, and OAuth secrets,
// then atomically publishes a clean replacement service set before reopening command admission.
// Active or queued transfers and unresolved recovery evidence block reset while preserving a usable app.
func (a *App) ClearLocalData() error {
	a.mu.Lock()
	if a.closing {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.resetting {
		a.mu.Unlock()
		return errors.New("local data reset already in progress")
	}
	a.resetting = true
	doneCh := make(chan struct{})
	a.resetDone = doneCh
	oldOpCancel := a.opCancel
	store, mgr, authSvc, dataDir, ctx := a.store, a.manager, a.authSvc, a.dataDir, a.ctx
	stepHook := a.onClearStep
	closeFn := a.closeStoreFn
	reinitFn := a.reinitDBFn
	wasUnavailable := a.unavailable
	a.mu.Unlock()

	finishReset := func(markUnavailable bool, initErr string, restoreLiveContext bool) {
		a.mu.Lock()
		a.resetting = false
		a.resetDone = nil
		if markUnavailable {
			a.unavailable = true
			a.initErr = initErr
			a.store = nil
			a.manager = nil
			a.authSvc = nil
			a.driveCli = nil
			a.downloadClient = nil
			a.pendingReplaceApprovals = nil
			a.batchReplaceApprovals = nil
			a.pendingCleanupCount = 0
			a.pendingCleanupUnknown = true
			a.pendingCleanupErr = "application store unavailable; recovery status unknown"
		} else {
			a.unavailable = false
			a.initErr = ""
			if restoreLiveContext && !a.closing {
				parentCtx := a.ctx
				if parentCtx == nil {
					parentCtx = context.Background()
				}
				a.opCtx, a.opCancel = context.WithCancel(parentCtx)
			}
		}
		a.mu.Unlock()
		close(doneCh)
	}

	// Cancel pending preflight/browser network admission before waiting on in-flight callers.
	if oldOpCancel != nil {
		oldOpCancel()
	}
	if stepHook != nil {
		stepHook("after_freeze")
	}
	// Release all locks while draining in-flight commands so they can complete cleanly.
	a.transfers.Wait()
	if stepHook != nil {
		stepHook("after_quiesce")
	}

	if store == nil && !wasUnavailable {
		finishReset(false, "", true)
		return errors.New("application store not initialized")
	}

	// Authoritative precondition checks with admission frozen and no in-flight callers.
	if store != nil {
		if mgr != nil && mgr.HasRunnable() {
			finishReset(false, "", true)
			return errors.New("pause or cancel active transfers before clearing local data")
		}
		jobs, err := store.ListJobs(context.Background())
		if err != nil {
			finishReset(false, "", true)
			return err
		}
		for _, j := range jobs {
			switch j.State {
			case transfer.StateQueued, transfer.StatePreparing, transfer.StateTransferring,
				transfer.StateRetryWaiting, transfer.StateVerifying, transfer.StatePausing, transfer.StateCancelling:
				finishReset(false, "", true)
				return errors.New("pause or cancel active transfers before clearing local data")
			}
		}
		intents, err := store.ListCleanupIntents(context.Background())
		if err != nil {
			finishReset(false, "", true)
			return err
		}
		if len(intents) > 0 {
			finishReset(false, "", true)
			return errors.New("unresolved cleanup recovery items exist; resolve them before clearing local data")
		}
		replaceJournals, err := store.ListReplaceJournals(context.Background())
		if err != nil {
			finishReset(false, "", true)
			return err
		}
		if len(replaceJournals) > 0 {
			finishReset(false, "", true)
			return errors.New("unresolved replacement recovery journals exist; resolve them before clearing local data")
		}
	}

	// Irreversible teardown: shut down idle manager, join detached token refresh, close store, remove DB files.
	if mgr != nil {
		mgr.Shutdown()
	}
	if authSvc != nil {
		authSvc.Close()
	}
	if store != nil {
		if closeFn == nil {
			closeFn = func(s *checkpoint.SQLiteStore) error { return s.Close() }
		}
		if err := closeFn(store); err != nil {
			finishReset(true, "reset failed closing database: "+err.Error(), false)
			return err
		}
	}

	for _, name := range []string{"gdtm.db", "gdtm.db-wal", "gdtm.db-shm"} {
		if err := os.Remove(filepath.Join(dataDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			finishReset(true, "reset failed removing database file: "+err.Error(), false)
			return err
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if reinitFn == nil {
		reinitFn = a.initWithDBPath
	}
	if err := reinitFn(ctx, filepath.Join(dataDir, "gdtm.db")); err != nil {
		finishReset(true, "reset failed reinitializing store: "+err.Error(), false)
		return err
	}

	finishReset(false, "", false)
	return nil
}
