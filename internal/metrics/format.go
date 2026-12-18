package metrics

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// TotalChunks computes ceil(total / chunkSize) using overflow-safe integer division.
func TotalChunks(totalBytes, chunkSize int64) int64 {
	if totalBytes <= 0 || chunkSize <= 0 {
		return 0
	}
	q := totalBytes / chunkSize
	if totalBytes%chunkSize != 0 {
		q++
	}
	return q
}

// CompletedChunks returns floor(completed / chunkSize), or TotalChunks when all bytes are committed.
func CompletedChunks(completedBytes, totalBytes, chunkSize int64) int64 {
	if totalBytes <= 0 || chunkSize <= 0 {
		return 0
	}
	if completedBytes >= totalBytes {
		return TotalChunks(totalBytes, chunkSize)
	}
	if completedBytes <= 0 {
		return 0
	}
	return completedBytes / chunkSize
}

// CurrentChunk returns 1-based current chunk index, or "—" when not applicable.
func CurrentChunk(completedBytes, totalBytes, chunkSize int64, completed bool) string {
	if completed || totalBytes <= 0 || chunkSize <= 0 {
		return "—"
	}
	tot := TotalChunks(totalBytes, chunkSize)
	comp := CompletedChunks(completedBytes, totalBytes, chunkSize)
	cur := comp + 1
	if cur > tot {
		cur = tot
	}
	return fmt.Sprintf("%d", cur)
}

// PercentValue keeps the bar and the label below 100 until completion.
func PercentValue(n, total int64, completed bool, precision int) float64 {
	if completed && n >= total {
		return 100
	}
	if n <= 0 || total <= 0 {
		return 0
	}
	precision = min(6, max(0, precision))
	return min(float64(n)/float64(total)*100, 100-math.Pow10(-precision))
}

func FormatPercent(n, total int64, completed bool, precision int) string {
	precision = min(6, max(0, precision))
	return fmt.Sprintf("%.*f%%", precision, PercentValue(n, total, completed, precision))
}

// FormatFraction formats "completed / total UNIT" using a single unit chosen from totalBytes.
func FormatFraction(completedBytes, totalBytes int64, unitSystem UnitSystem, precision int) string {
	base := 1024.0
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	if unitSystem == UnitSI {
		base = 1000.0
		units = []string{"B", "kB", "MB", "GB", "TB"}
	}

	idx := 0
	val := float64(totalBytes)
	for idx < len(units)-1 && val >= base {
		val /= base
		idx++
	}
	div := math.Pow(base, float64(idx))
	compVal := float64(completedBytes) / div
	totVal := float64(totalBytes) / div
	if idx == 0 {
		return fmt.Sprintf("%d / %d %s", completedBytes, totalBytes, units[0])
	}
	return fmt.Sprintf("%.*f / %.*f %s", precision, compVal, precision, totVal, units[idx])
}

// FormatSpeed formats bytes/sec according to SpeedUnit and precision.
func FormatSpeed(bytesPerSec float64, unit SpeedUnit, precision int) string {
	if math.IsNaN(bytesPerSec) || math.IsInf(bytesPerSec, 0) || bytesPerSec < 0 {
		bytesPerSec = 0
	}
	switch unit {
	case SpeedBs:
		return fmt.Sprintf("%.0f B/s", bytesPerSec)
	case SpeedKiBs:
		return fmt.Sprintf("%.*f KiB/s", precision, bytesPerSec/1024.0)
	case SpeedGiBs:
		return fmt.Sprintf("%.*f GiB/s", precision, bytesPerSec/(1024.0*1024.0*1024.0))
	case SpeedKBs:
		return fmt.Sprintf("%.*f kB/s", precision, bytesPerSec/1_000.0)
	case SpeedMBs:
		return fmt.Sprintf("%.*f MB/s", precision, bytesPerSec/1_000_000.0)
	case SpeedGBs:
		return fmt.Sprintf("%.*f GB/s", precision, bytesPerSec/1_000_000_000.0)
	case SpeedKbps:
		return fmt.Sprintf("%.*f kbps", precision, bytesPerSec/125.0)
	case SpeedMbps:
		return fmt.Sprintf("%.*f Mbps", precision, bytesPerSec/125_000.0)
	case SpeedGbps:
		return fmt.Sprintf("%.*f Gbps", precision, bytesPerSec/125_000_000.0)
	default: // SpeedMiBs
		return fmt.Sprintf("%.*f MiB/s", precision, bytesPerSec/(1024.0*1024.0))
	}
}

// FormatETA formats remaining time from remainingBytes and bytesPerSec.
func FormatETA(remainingBytes int64, bytesPerSec float64, format string) string {
	if remainingBytes <= 0 || bytesPerSec <= 0 || math.IsNaN(bytesPerSec) || math.IsInf(bytesPerSec, 0) {
		return "—"
	}
	seconds := math.Round(float64(remainingBytes) / bytesPerSec)
	if seconds > float64(math.MaxInt64/int64(time.Second)) {
		return "—"
	}
	d := time.Duration(max(1, seconds)) * time.Second
	h := int64(d.Hours())
	m := int64(d.Minutes()) % 60
	s := int64(d.Seconds()) % 60
	if format == "compact" {
		if h > 0 {
			return fmt.Sprintf("%dh %dm %ds", h, m, s)
		}
		if m > 0 {
			return fmt.Sprintf("%dm %ds", m, s)
		}
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

// FormatIntWithGrouping formats an int64 with comma grouping when enabled.
func FormatIntWithGrouping(n int64, grouping bool) string {
	s := fmt.Sprintf("%d", n)
	if !grouping || len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}

// FormatSize formats a single byte count using the selected unit system (e.g. "64 MiB").
func FormatSize(bytes int64, unitSystem UnitSystem, precision int) string {
	base := 1024.0
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	if unitSystem == UnitSI {
		base = 1000.0
		units = []string{"B", "kB", "MB", "GB", "TB"}
	}
	idx := 0
	val := float64(bytes)
	for idx < len(units)-1 && val >= base {
		val /= base
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d %s", bytes, units[0])
	}
	return fmt.Sprintf("%.*f %s", precision, val, units[idx])
}
