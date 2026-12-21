package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

var ErrPathReserved = errors.New("destination or source path is already in use by another transfer")

type resolvedPath struct {
	key        string
	fileInfo   os.FileInfo
	parentInfo os.FileInfo
	relSuffix  string
}

// PathConflict records a startup reservation conflict for an unfinished job.
type PathConflict struct {
	JobID  transfer.JobID
	Path   string
	Reason string
}

func normalizePathKey(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	} else {
		p = filepath.Clean(p)
	}
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

// resolvePathIdentity resolves canonical key (including existing parent symlinks/junctions)
// and os.FileInfo when the path exists on disk. Non-ErrNotExist stat errors fail safely.
func resolvePathIdentity(p string) (resolvedPath, error) {
	if p == "" {
		return resolvedPath{}, nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return resolvedPath{}, err
	}
	info, err := os.Stat(abs)
	if err == nil {
		chosen := abs
		if real, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
			chosen = real
		}
		return resolvedPath{key: normalizePathKey(chosen), fileInfo: info}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return resolvedPath{}, err
	}

	// Path does not exist yet: walk up to the nearest existing ancestor to resolve parent aliases.
	var suffix []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if infoAnc, statErr := os.Stat(cur); statErr == nil {
			base := cur
			if realAnc, evalErr := filepath.EvalSymlinks(cur); evalErr == nil {
				base = realAnc
			}
			var relParts []string
			for i := len(suffix) - 1; i >= 0; i-- {
				base = filepath.Join(base, suffix[i])
				relParts = append(relParts, suffix[i])
			}
			rel := filepath.Join(relParts...)
			if runtime.GOOS == "windows" {
				rel = strings.ToLower(rel)
			}
			return resolvedPath{
				key:        normalizePathKey(base),
				parentInfo: infoAnc,
				relSuffix:  rel,
			}, nil
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return resolvedPath{}, statErr
		}
	}
	return resolvedPath{key: normalizePathKey(abs)}, nil
}

func sameResolved(res resolvedPath, existing resolvedPath) bool {
	if res.key != "" && res.key == existing.key {
		return true
	}
	if res.fileInfo != nil && existing.fileInfo != nil && os.SameFile(res.fileInfo, existing.fileInfo) {
		return true
	}
	if res.parentInfo != nil && existing.parentInfo != nil && res.relSuffix != "" && res.relSuffix == existing.relSuffix && os.SameFile(res.parentInfo, existing.parentInfo) {
		return true
	}
	return false
}

type jobOwnedKeys struct {
	targets []string
	parts   []string
	uploads []string
}

// pathRegistry tracks active/queued/paused download targets, .part files, and upload sources
// so concurrent or queued jobs cannot collide or overwrite an active upload source.
type pathRegistry struct {
	mu              sync.Mutex
	downloadTargets map[string]transfer.JobID
	partPaths       map[string]transfer.JobID
	uploadSources   map[string]map[transfer.JobID]struct{}
	targetInfos     map[string]resolvedPath
	partInfos       map[string]resolvedPath
	uploadInfos     map[string]resolvedPath
	byJob           map[transfer.JobID]*jobOwnedKeys
	conflicts       map[transfer.JobID]string
}

func newPathRegistry() *pathRegistry {
	return &pathRegistry{
		downloadTargets: make(map[string]transfer.JobID),
		partPaths:       make(map[string]transfer.JobID),
		uploadSources:   make(map[string]map[transfer.JobID]struct{}),
		targetInfos:     make(map[string]resolvedPath),
		partInfos:       make(map[string]resolvedPath),
		uploadInfos:     make(map[string]resolvedPath),
		byJob:           make(map[transfer.JobID]*jobOwnedKeys),
		conflicts:       make(map[transfer.JobID]string),
	}
}

func appendUniqueKey(keys []string, key string) []string {
	if slices.Contains(keys, key) {
		return keys
	}
	return append(keys, key)
}

func (r *pathRegistry) ensureOwnedLocked(jobID transfer.JobID) *jobOwnedKeys {
	if r.byJob == nil {
		r.byJob = make(map[transfer.JobID]*jobOwnedKeys)
	}
	owned := r.byJob[jobID]
	if owned == nil {
		owned = &jobOwnedKeys{}
		r.byJob[jobID] = owned
	}
	return owned
}

func (r *pathRegistry) addTargetLocked(jobID transfer.JobID, res resolvedPath) {
	if res.key == "" {
		return
	}
	r.downloadTargets[res.key] = jobID
	r.targetInfos[res.key] = res
	owned := r.ensureOwnedLocked(jobID)
	owned.targets = appendUniqueKey(owned.targets, res.key)
}

func (r *pathRegistry) addPartLocked(jobID transfer.JobID, res resolvedPath) {
	if res.key == "" {
		return
	}
	r.partPaths[res.key] = jobID
	r.partInfos[res.key] = res
	owned := r.ensureOwnedLocked(jobID)
	owned.parts = appendUniqueKey(owned.parts, res.key)
}

func (r *pathRegistry) addUploadLocked(jobID transfer.JobID, res resolvedPath) {
	if res.key == "" {
		return
	}
	owners := r.uploadSources[res.key]
	if owners == nil {
		owners = make(map[transfer.JobID]struct{})
		r.uploadSources[res.key] = owners
	}
	owners[jobID] = struct{}{}
	r.uploadInfos[res.key] = res
	owned := r.ensureOwnedLocked(jobID)
	owned.uploads = appendUniqueKey(owned.uploads, res.key)
}

func (r *pathRegistry) isDownloadCollisionLocked(jobID transfer.JobID, res resolvedPath) bool {
	if res.key == "" {
		return false
	}
	for k, owner := range r.downloadTargets {
		existing := r.targetInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if owner != jobID && sameResolved(res, existing) {
			return true
		}
	}
	for k, owner := range r.partPaths {
		existing := r.partInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if owner != jobID && sameResolved(res, existing) {
			return true
		}
	}
	for k, owners := range r.uploadSources {
		if len(owners) == 0 {
			continue
		}
		existing := r.uploadInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if sameResolved(res, existing) {
			for owner := range owners {
				if owner != jobID {
					return true
				}
			}
		}
	}
	return false
}

func (r *pathRegistry) isUploadCollisionLocked(jobID transfer.JobID, res resolvedPath) bool {
	if res.key == "" {
		return false
	}
	for k, owner := range r.downloadTargets {
		existing := r.targetInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if owner != jobID && sameResolved(res, existing) {
			return true
		}
	}
	for k, owner := range r.partPaths {
		existing := r.partInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if owner != jobID && sameResolved(res, existing) {
			return true
		}
	}
	return false
}

type downloadCandidate struct {
	JobID        transfer.JobID
	TargetPath   string
	PartPath     string
	OriginalName string
	targetRes    resolvedPath
	partRes      resolvedPath
}

func newDownloadCandidate(jobID transfer.JobID, destDir, name string) (downloadCandidate, error) {
	if jobID == "" {
		return downloadCandidate{}, ErrPathReserved
	}
	targetPath, err := platform.SafeTargetPath(destDir, name)
	if err != nil {
		return downloadCandidate{}, err
	}
	partPath := platform.PartFilePath(targetPath, string(jobID))
	tRes, err := resolvePathIdentity(targetPath)
	if err != nil {
		return downloadCandidate{}, err
	}
	pRes, err := resolvePathIdentity(partPath)
	if err != nil {
		return downloadCandidate{}, err
	}
	if tRes.key == "" || pRes.key == "" || sameResolved(tRes, pRes) {
		return downloadCandidate{}, ErrPathReserved
	}
	return downloadCandidate{
		JobID:        jobID,
		TargetPath:   targetPath,
		PartPath:     partPath,
		OriginalName: filepath.Base(targetPath),
		targetRes:    tRes,
		partRes:      pRes,
	}, nil
}

// ReserveDownload reserves targetPath and partPath for jobID.
func (r *pathRegistry) ReserveDownload(jobID transfer.JobID, targetPath, partPath string) error {
	if r == nil {
		return nil
	}
	tRes, err := resolvePathIdentity(targetPath)
	if err != nil {
		return err
	}
	pRes, err := resolvePathIdentity(partPath)
	if err != nil {
		return err
	}
	if tRes.key != "" && pRes.key != "" && sameResolved(tRes, pRes) {
		return ErrPathReserved
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isDownloadCollisionLocked(jobID, tRes) || r.isDownloadCollisionLocked(jobID, pRes) {
		return ErrPathReserved
	}
	r.addTargetLocked(jobID, tRes)
	r.addPartLocked(jobID, pRes)
	return nil
}

// ReserveNewDownload validates and atomically reserves a canonical download candidate.
func (r *pathRegistry) ReserveNewDownload(jobID transfer.JobID, destDir, desiredName string, rejectExistingTarget bool) (downloadCandidate, error) {
	cand, err := newDownloadCandidate(jobID, destDir, desiredName)
	if err != nil {
		return downloadCandidate{}, err
	}

	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.isDownloadCollisionLocked(jobID, cand.targetRes) || r.isDownloadCollisionLocked(jobID, cand.partRes) {
			return downloadCandidate{}, ErrPathReserved
		}
	}
	if rejectExistingTarget {
		if _, err := os.Stat(cand.TargetPath); err == nil {
			return downloadCandidate{}, fmt.Errorf("%w: %s", platform.ErrTargetExists, cand.OriginalName)
		} else if !errors.Is(err, os.ErrNotExist) {
			return downloadCandidate{}, err
		}
	}
	if _, err := os.Stat(cand.PartPath); err == nil {
		return downloadCandidate{}, fmt.Errorf("%w: %s", platform.ErrTargetExists, filepath.Base(cand.PartPath))
	} else if !errors.Is(err, os.ErrNotExist) {
		return downloadCandidate{}, err
	}
	if r != nil {
		r.addTargetLocked(jobID, cand.targetRes)
		r.addPartLocked(jobID, cand.partRes)
	}
	return cand, nil
}

// ReserveUniqueDownload finds a name not present on disk and not reserved in pathRegistry,
// and atomically reserves both targetPath and canonical partPath for jobID.
func (r *pathRegistry) ReserveUniqueDownload(jobID transfer.JobID, destDir, desiredName string) (downloadCandidate, error) {
	if _, err := platform.SafeTargetPath(destDir, desiredName); err != nil {
		return downloadCandidate{}, err
	}
	ext := filepath.Ext(desiredName)
	stem := strings.TrimSuffix(desiredName, ext)

	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	for i := 0; i < 10000; i++ {
		candidateName := desiredName
		if i > 0 {
			candidateName = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		cand, err := newDownloadCandidate(jobID, destDir, candidateName)
		if err != nil {
			return downloadCandidate{}, err
		}
		if r != nil && (r.isDownloadCollisionLocked(jobID, cand.targetRes) || r.isDownloadCollisionLocked(jobID, cand.partRes)) {
			continue
		}
		if _, err := os.Stat(cand.TargetPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return downloadCandidate{}, err
		}
		if _, err := os.Stat(cand.PartPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return downloadCandidate{}, err
		}
		if r != nil {
			r.addTargetLocked(jobID, cand.targetRes)
			r.addPartLocked(jobID, cand.partRes)
		}
		return cand, nil
	}
	return downloadCandidate{}, fmt.Errorf("could not allocate unique filename for %q", desiredName)
}

// SuggestUniqueName returns an advisory unique target path and filename that is neither
// present on disk nor reserved in pathRegistry. It does not reserve the suggested name.
func (r *pathRegistry) SuggestUniqueName(destDir, desiredName string) (string, string, error) {
	if _, err := platform.SafeTargetPath(destDir, desiredName); err != nil {
		return "", "", err
	}
	ext := filepath.Ext(desiredName)
	stem := strings.TrimSuffix(desiredName, ext)

	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	for i := 0; i < 10000; i++ {
		candidateName := desiredName
		if i > 0 {
			candidateName = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		targetPath, err := platform.SafeTargetPath(destDir, candidateName)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Stat(targetPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		res, err := resolvePathIdentity(targetPath)
		if err != nil {
			return "", "", err
		}
		if r != nil && r.isDownloadCollisionLocked("", res) {
			continue
		}
		return targetPath, candidateName, nil
	}
	return "", "", fmt.Errorf("%w: could not find unique filename for %q", platform.ErrTargetExists, desiredName)
}

// ReserveUpload registers localPath as an active upload source, rejecting if it is
// currently reserved as a download target or .part file.
func (r *pathRegistry) ReserveUpload(jobID transfer.JobID, localPath string) error {
	if r == nil {
		return nil
	}
	res, err := resolvePathIdentity(localPath)
	if err != nil {
		return err
	}
	if res.key == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isUploadCollisionLocked(jobID, res) {
		return ErrPathReserved
	}
	r.addUploadLocked(jobID, res)
	return nil
}

// ReleaseTarget removes download target reservations owned by jobID while preserving
// any .part path reservation still awaiting cleanup after cancellation.
func (r *pathRegistry) ReleaseTarget(jobID transfer.JobID) {
	if r == nil || jobID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	owned := r.byJob[jobID]
	if owned == nil {
		return
	}
	for _, k := range owned.targets {
		if r.downloadTargets[k] == jobID {
			delete(r.downloadTargets, k)
			delete(r.targetInfos, k)
		}
	}
	owned.targets = nil
	if len(owned.parts) == 0 && len(owned.uploads) == 0 {
		delete(r.byJob, jobID)
	}
}

// Release removes all path reservations owned by jobID in O(owned keys) time
// without scanning unrelated entries or performing file-system work.
func (r *pathRegistry) Release(jobID transfer.JobID) {
	if r == nil || jobID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.conflicts, jobID)
	owned := r.byJob[jobID]
	if owned == nil {
		return
	}
	delete(r.byJob, jobID)
	for _, k := range owned.targets {
		if r.downloadTargets[k] == jobID {
			delete(r.downloadTargets, k)
			delete(r.targetInfos, k)
		}
	}
	for _, k := range owned.parts {
		if r.partPaths[k] == jobID {
			delete(r.partPaths, k)
			delete(r.partInfos, k)
		}
	}
	for _, k := range owned.uploads {
		if owners, ok := r.uploadSources[k]; ok {
			delete(owners, jobID)
			if len(owners) == 0 {
				delete(r.uploadSources, k)
				delete(r.uploadInfos, k)
			}
		}
	}
}

// IsTargetReserved reports whether path is currently reserved by any unfinished job.
func (r *pathRegistry) IsTargetReserved(path string) bool {
	if r == nil {
		return false
	}
	res, err := resolvePathIdentity(path)
	if err != nil {
		return true
	}
	if res.key == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.isDownloadCollisionLocked("", res)
}

// ConflictReason returns the startup conflict reason for jobID, if any.
func (r *pathRegistry) ConflictReason(jobID transfer.JobID) string {
	if r == nil || jobID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conflicts[jobID]
}

// RecordConflict quarantines jobID with an actionable conflict reason until resolved.
func (r *pathRegistry) RecordConflict(jobID transfer.JobID, reason string) {
	if r == nil || jobID == "" || reason == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conflicts[jobID] = reason
}

// OwnerOf returns the job ID currently holding a target or part reservation for path, if any.
func (r *pathRegistry) OwnerOf(path string) transfer.JobID {
	if r == nil || path == "" {
		return ""
	}
	res, err := resolvePathIdentity(path)
	if err != nil || res.key == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, owner := range r.partPaths {
		existing := r.partInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if sameResolved(res, existing) {
			return owner
		}
	}
	for k, owner := range r.downloadTargets {
		existing := r.targetInfos[k]
		if existing.key == "" {
			existing.key = k
		}
		if sameResolved(res, existing) {
			return owner
		}
	}
	return ""
}

// RecheckUpload verifies before opening that localPath is not blocked by a startup conflict
// or a colliding download reservation.
func (r *pathRegistry) RecheckUpload(jobID transfer.JobID, localPath string) error {
	if r == nil {
		return nil
	}
	res, err := resolvePathIdentity(localPath)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason := r.conflicts[jobID]; reason != "" {
		return fmt.Errorf("%w: %s", ErrPathReserved, reason)
	}
	if r.isUploadCollisionLocked(jobID, res) {
		return ErrPathReserved
	}
	return nil
}

// BindPartIdentity binds the opened file's f.Stat() identity to jobID's reservation
// before any truncate or write, rejecting non-regular files and alias collisions.
func (r *pathRegistry) BindPartIdentity(jobID transfer.JobID, partPath string, info os.FileInfo) error {
	if r == nil {
		return nil
	}
	if info == nil || !info.Mode().IsRegular() {
		return errors.New("partial file must be a regular file")
	}
	pRes, err := resolvePathIdentity(partPath)
	if err != nil {
		return err
	}
	pRes.fileInfo = info
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason := r.conflicts[jobID]; reason != "" {
		return fmt.Errorf("%w: %s", ErrPathReserved, reason)
	}
	if owner, ok := r.partPaths[pRes.key]; ok && owner != jobID {
		return ErrPathReserved
	}
	if r.isDownloadCollisionLocked(jobID, pRes) {
		return ErrPathReserved
	}
	if owned := r.byJob[jobID]; owned != nil {
		for _, k := range owned.targets {
			if r.downloadTargets[k] != jobID {
				continue
			}
			existing := r.targetInfos[k]
			if existing.key == "" {
				existing.key = k
			}
			if sameResolved(pRes, existing) {
				return ErrPathReserved
			}
		}
	}
	r.addPartLocked(jobID, pRes)
	return nil
}

// RecheckDownload verifies before opening or finalizing that targetPath and partPath
// are not blocked by a startup conflict or a colliding reservation.
func (r *pathRegistry) RecheckDownload(jobID transfer.JobID, targetPath, partPath string) error {
	if r == nil {
		return nil
	}
	tRes, err := resolvePathIdentity(targetPath)
	if err != nil {
		return err
	}
	pRes, err := resolvePathIdentity(partPath)
	if err != nil {
		return err
	}
	if tRes.key != "" && pRes.key != "" && sameResolved(tRes, pRes) {
		return ErrPathReserved
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason := r.conflicts[jobID]; reason != "" {
		return fmt.Errorf("%w: %s", ErrPathReserved, reason)
	}
	if r.isDownloadCollisionLocked(jobID, tRes) || r.isDownloadCollisionLocked(jobID, pRes) {
		return ErrPathReserved
	}
	return nil
}

// RebuildFromJobs restores reservations for all unfinished jobs on startup in deterministic order
// and records any conflicts without mutating database rows or files.
func (r *pathRegistry) RebuildFromJobs(jobs []*transfer.Job) []PathConflict {
	if r == nil {
		return nil
	}
	active := make([]*transfer.Job, 0, len(jobs))
	for _, j := range jobs {
		if j != nil && !transfer.IsTerminal(j.State) {
			active = append(active, j)
		}
	}
	sort.Slice(active, func(i, j int) bool {
		if !active[i].CreatedAt.Equal(active[j].CreatedAt) {
			return active[i].CreatedAt.Before(active[j].CreatedAt)
		}
		return active[i].ID < active[j].ID
	})

	var conflicts []PathConflict
	for _, j := range active {
		if j.Direction == transfer.DirectionUpload {
			if err := r.ReserveUpload(j.ID, j.LocalPath); err != nil {
				reason := fmt.Sprintf("startup path conflict for upload %q: %v", j.LocalPath, err)
				r.mu.Lock()
				r.conflicts[j.ID] = reason
				r.mu.Unlock()
				conflicts = append(conflicts, PathConflict{JobID: j.ID, Path: j.LocalPath, Reason: reason})
			}
			continue
		}
		part := j.PartPath
		if part == "" && j.LocalPath != "" {
			part = platform.PartFilePath(j.LocalPath, string(j.ID))
		}
		if err := r.ReserveDownload(j.ID, j.LocalPath, part); err != nil {
			reason := fmt.Sprintf("startup path conflict for download %q: %v", j.LocalPath, err)
			r.mu.Lock()
			r.conflicts[j.ID] = reason
			r.mu.Unlock()
			conflicts = append(conflicts, PathConflict{JobID: j.ID, Path: j.LocalPath, Reason: reason})
		}
	}
	return conflicts
}
