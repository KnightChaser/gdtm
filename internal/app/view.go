package app

import (
	"fmt"
	"math"
	"time"

	"github.com/KnightChaser/gdtm/internal/integrity"
	"github.com/KnightChaser/gdtm/internal/metrics"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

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
	InFlightBytes       int64     `json:"inFlightBytes"`
	ActivityText        string    `json:"activityText"`
	ChunkBytes          int64     `json:"chunkBytes"`
	ChunkTotalText      string    `json:"chunkTotalText"`
	Hash                *HashView `json:"hash,omitempty"`
	Revision           uint64    `json:"revision"`
	AccountResolved    bool      `json:"accountResolved,omitempty"`
	CanPause           bool      `json:"canPause,omitempty"`
	CanResume          bool      `json:"canResume,omitempty"`
	CanRetry           bool      `json:"canRetry,omitempty"`
	CanRestart         bool      `json:"canRestart,omitempty"`
	CanAcceptUnverified bool     `json:"canAcceptUnverified,omitempty"`
	ID                 string    `json:"id"`
	Direction          string    `json:"direction"`
	OriginalName       string    `json:"originalName"`
	LocalPath          string    `json:"localPath"`
	RemoteParentID     string    `json:"remoteParentId,omitempty"`
	RemoteFileID       string    `json:"remoteFileId,omitempty"`
	State              string    `json:"state"`
	TotalBytes         string    `json:"totalBytes"`
	ConfirmedBytes     string    `json:"confirmedBytes"`
	PercentText        string    `json:"percentText"`
	PercentValue       float64   `json:"percentValue"`
	FractionText       string    `json:"fractionText"`
	RemainingText      string    `json:"remainingText,omitempty"`
	SpeedText          string    `json:"speedText"`
	SpeedLimitText     string    `json:"speedLimitText,omitempty"`
	AvgSpeedText       string    `json:"avgSpeedText,omitempty"`
	SpeedBPS           float64   `json:"speedBps,omitempty"`
	ETAText            string    `json:"etaText"`
	ETASeconds         int64     `json:"etaSeconds,omitempty"`
	ElapsedText        string    `json:"elapsedText,omitempty"`
	FinishAtText       string    `json:"finishAtText,omitempty"`
	ChunkSizeText      string    `json:"chunkSizeText"`
	ChunksText         string    `json:"chunksText"`
	CurrentChunkText   string    `json:"currentChunkText"`
	CheckpointText     string    `json:"checkpointText"`
	CreatedAtText      string    `json:"createdAtText"`
	UpdatedAtText      string    `json:"updatedAtText"`
	UpdatedAtUnix      int64     `json:"updatedAtUnix,omitempty"`
	SourceChecksum     string    `json:"sourceChecksum,omitempty"`
	RemoteChecksum     string    `json:"remoteChecksum,omitempty"`
	RetryCount         int       `json:"retryCount"`
	ErrorCategory      string    `json:"errorCategory,omitempty"`
	SanitizedError     string    `json:"sanitizedError,omitempty"`
	VerificationLevel  string    `json:"verificationLevel,omitempty"`
	VerificationResult string    `json:"verificationResult,omitempty"`
	SessionWarning     string    `json:"sessionWarning,omitempty"`
}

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
			speedText = metrics.FormatSpeedWithGrouping(h.BytesPerSec, p.SpeedUnit, p.SpeedPrecision, p.LocaleGrouping)
			etaText = metrics.FormatETA(h.TotalBytes-h.ProcessedBytes, h.BytesPerSec, p.ETAFormat)
		}
		doneHash := h.TotalBytes > 0 && h.ProcessedBytes >= h.TotalBytes
		hashView = &HashView{
			Phase:          string(h.Phase),
			ProcessedBytes: fmt.Sprintf("%d", h.ProcessedBytes),
			TotalBytes:     fmt.Sprintf("%d", h.TotalBytes),
			PercentText:    metrics.FormatPercent(h.ProcessedBytes, h.TotalBytes, doneHash, p.PercentPrecision),
			PercentValue:   metrics.PercentValue(h.ProcessedBytes, h.TotalBytes, doneHash, p.PercentPrecision),
			FractionText:   metrics.FormatFractionWithOptions(h.ProcessedBytes, h.TotalBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
			SpeedText:      speedText,
			ETAText:        etaText,
		}
	}

	flags := transfer.AllowedActions(j, a.authSvc != nil)
	chunkBytes := min(j.ChunkSize, max(0, j.TotalBytes-j.ConfirmedOffset))

	var sessionWarning string
	if j.Direction == transfer.DirectionUpload && !transfer.IsTerminal(j.State) && j.State != transfer.StateTransferring && j.SessionLastActiveAt != nil {
		age := time.Since(*j.SessionLastActiveAt)
		if age >= 7*24*time.Hour {
			sessionWarning = "Upload session may have expired (~7-day Drive limit). Resume will verify and restart from 0 if needed."
		} else if age >= 5*24*time.Hour {
			sessionWarning = "Upload session nearing 7-day Drive inactivity limit. Resume soon to avoid restarting from 0."
		}
	}

	rem := max(int64(0), j.TotalBytes-j.ConfirmedOffset)
	var remainingText string
	if !completed && j.TotalBytes > 0 {
		remainingText = metrics.FormatSizeWithOptions(rem, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping)
	}
	avgSpeedText := "—"
	if live.UsefulBPS > 0 {
		avgSpeedText = metrics.FormatSpeedWithGrouping(live.UsefulBPS, p.SpeedUnit, p.SpeedPrecision, p.LocaleGrouping)
	}
	var elapsedText string
	if live.ElapsedSec > 0 {
		h := live.ElapsedSec / 3600
		m := (live.ElapsedSec % 3600) / 60
		s := live.ElapsedSec % 60
		elapsedText = fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	etaText := metrics.FormatETA(rem, live.UsefulBPS, p.ETAFormat)
	var etaSeconds int64
	if rem > 0 && live.UsefulBPS > 0 && !math.IsNaN(live.UsefulBPS) && !math.IsInf(live.UsefulBPS, 0) {
		secs := math.Round(float64(rem) / live.UsefulBPS)
		if secs <= float64(math.MaxInt64/int64(time.Second)) {
			etaSeconds = max(1, int64(secs))
		}
	}
	var finishAtText string
	if j.State == transfer.StateTransferring && rem > 0 {
		rate := live.UsefulBPS
		if rate <= 0 {
			rate = live.LocalBPS
		}
		if rate > 0 {
			finishAtText = time.Now().Add(time.Duration(float64(rem) / rate * float64(time.Second))).Local().Format("15:04")
		}
	}

	var speedLimitText string
	if j.Direction == transfer.DirectionUpload && p.UploadLimitBPS > 0 {
		speedLimitText = metrics.FormatSpeedWithGrouping(float64(p.UploadLimitBPS), p.SpeedUnit, p.SpeedPrecision, p.LocaleGrouping)
	} else if j.Direction == transfer.DirectionDownload && p.DownloadLimitBPS > 0 {
		speedLimitText = metrics.FormatSpeedWithGrouping(float64(p.DownloadLimitBPS), p.SpeedUnit, p.SpeedPrecision, p.LocaleGrouping)
	}

	return JobView{
		ID:                  string(j.ID),
		Direction:           string(j.Direction),
		OriginalName:        j.OriginalName,
		LocalPath:           j.LocalPath,
		RemoteParentID:      j.RemoteParentID,
		RemoteFileID:        j.RemoteFileID,
		State:               string(j.State),
		TotalBytes:          fmt.Sprintf("%d", j.TotalBytes),
		ConfirmedBytes:      fmt.Sprintf("%d", j.ConfirmedOffset),
		PercentText:         metrics.FormatPercent(j.ConfirmedOffset, j.TotalBytes, completed, p.PercentPrecision),
		PercentValue:        metrics.PercentValue(j.ConfirmedOffset, j.TotalBytes, completed, p.PercentPrecision),
		InFlightBytes:       live.InFlightBytes,
		ActivityText:        metrics.FormatSizeWithOptions(live.InFlightBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
		ChunkBytes:          chunkBytes,
		ChunkTotalText:      metrics.FormatSizeWithOptions(chunkBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
		Hash:                hashView,
		CanPause:            flags.Pause,
		CanResume:           flags.Resume,
		CanRetry:            flags.Retry,
		CanRestart:          flags.Restart,
		CanAcceptUnverified: flags.AcceptUnverified,
		FractionText:        metrics.FormatFractionWithOptions(j.ConfirmedOffset, j.TotalBytes, p.UnitSystem, p.SizeUnit, p.BytePrecision, p.LocaleGrouping),
		RemainingText:       remainingText,
		SpeedText:           metrics.FormatSpeedWithGrouping(live.LocalBPS, p.SpeedUnit, p.SpeedPrecision, p.LocaleGrouping),
		SpeedLimitText:      speedLimitText,
		AvgSpeedText:        avgSpeedText,
		SpeedBPS:            live.LocalBPS,
		ETAText:             etaText,
		ETASeconds:          etaSeconds,
		ElapsedText:         elapsedText,
		FinishAtText:        finishAtText,
		ChunkSizeText:       metrics.FormatSizeWithOptions(j.ChunkSize, p.UnitSystem, metrics.SizeAuto, 0, p.LocaleGrouping),
		ChunksText:          fmt.Sprintf("%d / %d", metrics.CompletedChunks(j.ConfirmedOffset, j.TotalBytes, j.ChunkSize), metrics.TotalChunks(j.TotalBytes, j.ChunkSize)),
		CurrentChunkText:    metrics.CurrentChunk(j.ConfirmedOffset, j.TotalBytes, j.ChunkSize, completed),
		CheckpointText:      cpText,
		CreatedAtText:       j.CreatedAt.Local().Format("2006-01-02 15:04:05"),
		UpdatedAtText:       j.UpdatedAt.Local().Format("2006-01-02 15:04:05"),
		UpdatedAtUnix:       j.UpdatedAt.Unix(),
		SourceChecksum:      j.SourceChecksum,
		RemoteChecksum:      j.RemoteChecksum,
		RetryCount:          j.RetryCount,
		ErrorCategory:       j.ErrorCategory,
		SanitizedError:      integrity.Redact(j.SanitizedError),
		VerificationLevel:   j.VerificationLevel,
		VerificationResult:  j.VerificationResult,
		SessionWarning:      sessionWarning,
	}
}
