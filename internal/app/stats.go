package app

import (
	"context"
	"encoding/json"

	"github.com/KnightChaser/gdtm/internal/checkpoint"
	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

const prefKeyLifetimeStats = "lifetime_stats"

type persistedStats struct {
	UploadedBytes   int64 `json:"uploadedBytes"`
	DownloadedBytes int64 `json:"downloadedBytes"`
	UploadedFiles   int64 `json:"uploadedFiles"`
	DownloadedFiles int64 `json:"downloadedFiles"`
}

// LifetimeStats describes cumulative transfer totals across the app's lifetime.
type LifetimeStats struct {
	UploadedBytes   int64  `json:"uploadedBytes"`
	DownloadedBytes int64  `json:"downloadedBytes"`
	UploadedFiles   int64  `json:"uploadedFiles"`
	DownloadedFiles int64  `json:"downloadedFiles"`
	TotalFiles      int64  `json:"totalFiles"`
	UploadedText    string `json:"uploadedText"`
	DownloadedText  string `json:"downloadedText"`
}

func (a *App) loadOrSeedStats(ctx context.Context, store *checkpoint.SQLiteStore) {
	if store == nil {
		return
	}
	counted := make(map[transfer.JobID]bool)
	var seeded persistedStats
	if jobs, err := store.ListJobs(ctx); err == nil {
		for _, j := range jobs {
			if j.State != transfer.StateCompleted {
				continue
			}
			counted[j.ID] = true
			switch j.Direction {
			case transfer.DirectionUpload:
				seeded.UploadedFiles++
				seeded.UploadedBytes += j.TotalBytes
			case transfer.DirectionDownload:
				seeded.DownloadedFiles++
				seeded.DownloadedBytes += j.TotalBytes
			}
		}
	}

	var loaded persistedStats
	hasPersisted := false
	if raw, err := store.GetPreference(ctx, prefKeyLifetimeStats); err == nil {
		if json.Unmarshal([]byte(raw), &loaded) == nil {
			hasPersisted = true
		}
	}
	changed := !hasPersisted
	if !hasPersisted {
		loaded = seeded
	} else {
		// Reconcile completed jobs committed right before a crash before recordCompletedJob ran,
		// without ever double-counting across repeated restarts.
		if loaded.UploadedFiles < seeded.UploadedFiles {
			loaded.UploadedFiles = seeded.UploadedFiles
			changed = true
		}
		if loaded.UploadedBytes < seeded.UploadedBytes {
			loaded.UploadedBytes = seeded.UploadedBytes
			changed = true
		}
		if loaded.DownloadedFiles < seeded.DownloadedFiles {
			loaded.DownloadedFiles = seeded.DownloadedFiles
			changed = true
		}
		if loaded.DownloadedBytes < seeded.DownloadedBytes {
			loaded.DownloadedBytes = seeded.DownloadedBytes
			changed = true
		}
	}
	if changed {
		if raw, err := json.Marshal(loaded); err == nil {
			_ = store.SetPreference(ctx, prefKeyLifetimeStats, string(raw))
		}
	}

	a.mu.Lock()
	a.stats = loaded
	a.countedCompleted = counted
	a.mu.Unlock()
}

func (a *App) recordCompletedJob(id transfer.JobID, direction transfer.Direction, totalBytes int64) {
	a.mu.Lock()
	if a.countedCompleted == nil {
		a.countedCompleted = make(map[transfer.JobID]bool)
	}
	if a.countedCompleted[id] {
		a.mu.Unlock()
		return
	}
	a.countedCompleted[id] = true
	switch direction {
	case transfer.DirectionUpload:
		a.stats.UploadedFiles++
		a.stats.UploadedBytes += totalBytes
	case transfer.DirectionDownload:
		a.stats.DownloadedFiles++
		a.stats.DownloadedBytes += totalBytes
	}
	raw, err := json.Marshal(a.stats)
	store := a.store
	a.mu.Unlock()

	if err == nil && store != nil {
		_ = store.SetPreference(context.Background(), prefKeyLifetimeStats, string(raw))
	}
}

// GetLifetimeStats returns cumulative upload/download totals formatted with user preferences.
func (a *App) GetLifetimeStats() LifetimeStats {
	a.mu.Lock()
	s := a.stats
	p := a.prefs
	a.mu.Unlock()

	return LifetimeStats{
		UploadedBytes:   s.UploadedBytes,
		DownloadedBytes: s.DownloadedBytes,
		UploadedFiles:   s.UploadedFiles,
		DownloadedFiles: s.DownloadedFiles,
		TotalFiles:      s.UploadedFiles + s.DownloadedFiles,
		UploadedText:    metrics.FormatSizeWithOptions(s.UploadedBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
		DownloadedText:  metrics.FormatSizeWithOptions(s.DownloadedBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
	}
}
