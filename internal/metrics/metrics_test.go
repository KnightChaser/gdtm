package metrics

import (
	"math"
	"testing"
	"time"
)

func TestSpec300GiBNumericFixture(t *testing.T) {
	const (
		total300GiB int64 = 322_122_547_200
		chunk64MiB  int64 = 64 * 1024 * 1024
	)
	// Nearest integer byte for 68.4% of 322,122,547,200
	completed := int64(math.Round(float64(total300GiB) * 0.684))

	if got := TotalChunks(total300GiB, chunk64MiB); got != 4800 {
		t.Fatalf("TotalChunks = %d, want 4800", got)
	}
	if got := CompletedChunks(completed, total300GiB, chunk64MiB); got != 3283 {
		t.Fatalf("CompletedChunks = %d, want 3283", got)
	}
	if got := CurrentChunk(completed, total300GiB, chunk64MiB, false); got != "3284" {
		t.Fatalf("CurrentChunk = %q, want 3284", got)
	}
	if got := FormatPercent(completed, total300GiB, false, 2); got != "68.40%" {
		t.Fatalf("FormatPercent = %q, want 68.40%%", got)
	}
	if got := FormatFraction(completed, total300GiB, UnitIEC, 2); got != "205.20 / 300.00 GiB" {
		t.Fatalf("FormatFraction = %q, want 205.20 / 300.00 GiB", got)
	}

	speedBps := 28.4 * 1024 * 1024
	if got := FormatETA(total300GiB-completed, speedBps, "hhmmss"); got != "00:56:58" {
		t.Fatalf("FormatETA = %q, want 00:56:58", got)
	}
}

func TestEdgeCasesZeroByteNear100MultiTiBAndEstimator(t *testing.T) {
	// Zero-byte
	if TotalChunks(0, DefaultChunkSizeBytes) != 0 {
		t.Fatal("zero-byte TotalChunks must be 0")
	}
	if CurrentChunk(0, 0, DefaultChunkSizeBytes, false) != "—" {
		t.Fatal("zero-byte CurrentChunk must be —")
	}
	if FormatPercent(0, 0, false, 2) != "0.00%" || FormatPercent(0, 0, true, 2) != "100.00%" {
		t.Fatal("zero-byte percent mismatch")
	}

	// Near-100% cap: incomplete transfer must never show 100.00%
	if got := FormatPercent(999_999_999, 1_000_000_000, false, 2); got != "99.99%" {
		t.Fatalf("near-100%% cap = %q, want 99.99%%", got)
	}

	// Multi-TiB (5 TiB)
	const fiveTiB int64 = 5 * 1024 * 1024 * 1024 * 1024
	if got := TotalChunks(fiveTiB, DefaultChunkSizeBytes); got != 81920 {
		t.Fatalf("5 TiB TotalChunks = %d, want 81920", got)
	}

	// Estimator with injectable clock and regression protection
	now := time.Unix(1000, 0)
	est := NewSpeedEstimator(10*time.Second, func() time.Time { return now })
	est.Record(100)
	now = now.Add(2 * time.Second)
	est.Record(2100)
	if bps := est.BytesPerSecond(); bps != 1000 {
		t.Fatalf("BytesPerSecond = %v, want 1000", bps)
	}
	// Regression resets window without negative speed
	now = now.Add(time.Second)
	est.Record(500)
	if bps := est.BytesPerSecond(); bps != 0 || math.IsNaN(bps) {
		t.Fatalf("BytesPerSecond after regression = %v, want 0", bps)
	}
}

func TestSizeUnitAndLocaleGrouping(t *testing.T) {
	if got := FormatSizeWithOptions(2048*1024, UnitIEC, SizeKiB, 0, true); got != "2,048 KiB" {
		t.Fatalf("got %q, want 2,048 KiB", got)
	}
	if got := FormatSizeWithOptions(2048*1024, UnitIEC, SizeKiB, 0, false); got != "2048 KiB" {
		t.Fatalf("got %q, want 2048 KiB", got)
	}
	if got := FormatFractionWithOptions(1000*1024, 2000*1024, UnitIEC, SizeKiB, 0, true); got != "1,000 / 2,000 KiB" {
		t.Fatalf("got %q, want 1,000 / 2,000 KiB", got)
	}
	if got := FormatSpeedWithGrouping(2048*1024, SpeedKiBs, 0, true); got != "2,048 KiB/s" {
		t.Fatalf("got %q, want 2,048 KiB/s", got)
	}
}
