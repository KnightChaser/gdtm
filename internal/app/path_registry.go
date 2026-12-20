package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

var ErrPathReserved = errors.New("destination or source path is already in use by another transfer")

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

// pathRegistry tracks active/queued/paused download targets, .part files, and upload sources
// so concurrent or queued jobs cannot collide or overwrite an active upload source.
type pathRegistry struct {
	mu              sync.Mutex
	downloadTargets map[string]transfer.JobID
	partPaths       map[string]transfer.JobID
	uploadSources   map[string]map[transfer.JobID]struct{}
}

func newPathRegistry() *pathRegistry {
	return &pathRegistry{
		downloadTargets: make(map[string]transfer.JobID),
		partPaths:       make(map[string]transfer.JobID),
		uploadSources:   make(map[string]map[transfer.JobID]struct{}),
	}
}

func (r *pathRegistry) isDownloadCollisionLocked(jobID transfer.JobID, key string) bool {
	if key == "" {
		return false
	}
	if owner, ok := r.downloadTargets[key]; ok && owner != jobID {
		return true
	}
	if owner, ok := r.partPaths[key]; ok && owner != jobID {
		return true
	}
	if owners := r.uploadSources[key]; len(owners) > 0 {
		for owner := range owners {
			if owner != jobID {
				return true
			}
		}
	}
	return false
}

type downloadCandidate struct {
	JobID        transfer.JobID
	TargetPath   string
	PartPath     string
	OriginalName string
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
	tKey := normalizePathKey(targetPath)
	pKey := normalizePathKey(partPath)
	if tKey == "" || pKey == "" || tKey == pKey {
		return downloadCandidate{}, ErrPathReserved
	}
	return downloadCandidate{
		JobID:        jobID,
		TargetPath:   targetPath,
		PartPath:     partPath,
		OriginalName: filepath.Base(targetPath),
	}, nil
}

// ReserveDownload reserves targetPath and partPath for jobID.
func (r *pathRegistry) ReserveDownload(jobID transfer.JobID, targetPath, partPath string) error {
	if r == nil {
		return nil
	}
	tKey := normalizePathKey(targetPath)
	pKey := normalizePathKey(partPath)
	if tKey != "" && pKey != "" && tKey == pKey {
		return ErrPathReserved
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isDownloadCollisionLocked(jobID, tKey) || r.isDownloadCollisionLocked(jobID, pKey) {
		return ErrPathReserved
	}
	if tKey != "" {
		r.downloadTargets[tKey] = jobID
	}
	if pKey != "" {
		r.partPaths[pKey] = jobID
	}
	return nil
}

// ReserveNewDownload validates and atomically reserves a canonical download candidate.
func (r *pathRegistry) ReserveNewDownload(jobID transfer.JobID, destDir, desiredName string, rejectExistingTarget bool) (downloadCandidate, error) {
	cand, err := newDownloadCandidate(jobID, destDir, desiredName)
	if err != nil {
		return downloadCandidate{}, err
	}
	tKey := normalizePathKey(cand.TargetPath)
	pKey := normalizePathKey(cand.PartPath)

	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.isDownloadCollisionLocked(jobID, tKey) || r.isDownloadCollisionLocked(jobID, pKey) {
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
		r.downloadTargets[tKey] = jobID
		r.partPaths[pKey] = jobID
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
		tKey := normalizePathKey(cand.TargetPath)
		pKey := normalizePathKey(cand.PartPath)
		if r != nil && (r.isDownloadCollisionLocked(jobID, tKey) || r.isDownloadCollisionLocked(jobID, pKey)) {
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
			r.downloadTargets[tKey] = jobID
			r.partPaths[pKey] = jobID
		}
		return cand, nil
	}
	return downloadCandidate{}, fmt.Errorf("could not allocate unique filename for %q", desiredName)
}

// ReserveUpload registers localPath as an active upload source, rejecting if it is
// currently reserved as a download target or .part file.
func (r *pathRegistry) ReserveUpload(jobID transfer.JobID, localPath string) error {
	if r == nil {
		return nil
	}
	key := normalizePathKey(localPath)
	if key == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner, ok := r.downloadTargets[key]; ok && owner != jobID {
		return ErrPathReserved
	}
	if owner, ok := r.partPaths[key]; ok && owner != jobID {
		return ErrPathReserved
	}
	owners := r.uploadSources[key]
	if owners == nil {
		owners = make(map[transfer.JobID]struct{})
		r.uploadSources[key] = owners
	}
	owners[jobID] = struct{}{}
	return nil
}

// Release removes all path reservations owned by jobID.
func (r *pathRegistry) Release(jobID transfer.JobID) {
	if r == nil || jobID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, owner := range r.downloadTargets {
		if owner == jobID {
			delete(r.downloadTargets, k)
		}
	}
	for k, owner := range r.partPaths {
		if owner == jobID {
			delete(r.partPaths, k)
		}
	}
	for k, owners := range r.uploadSources {
		delete(owners, jobID)
		if len(owners) == 0 {
			delete(r.uploadSources, k)
		}
	}
}

// IsTargetReserved reports whether path is currently reserved by any unfinished job.
func (r *pathRegistry) IsTargetReserved(path string) bool {
	if r == nil {
		return false
	}
	key := normalizePathKey(path)
	if key == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.downloadTargets[key]; ok {
		return true
	}
	if _, ok := r.partPaths[key]; ok {
		return true
	}
	return len(r.uploadSources[key]) > 0
}

// RebuildFromJobs restores reservations for all unfinished jobs on startup.
func (r *pathRegistry) RebuildFromJobs(jobs []*transfer.Job) {
	if r == nil {
		return
	}
	for _, j := range jobs {
		if j == nil || transfer.IsTerminal(j.State) {
			continue
		}
		if j.Direction == transfer.DirectionUpload {
			_ = r.ReserveUpload(j.ID, j.LocalPath)
		} else {
			part := j.PartPath
			if part == "" && j.LocalPath != "" {
				part = platform.PartFilePath(j.LocalPath, string(j.ID))
			}
			_ = r.ReserveDownload(j.ID, j.LocalPath, part)
		}
	}
}
