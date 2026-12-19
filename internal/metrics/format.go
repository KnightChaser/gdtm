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
	return FormatFractionWithOptions(completedBytes, totalBytes, unitSystem, SizeAuto, precision, false)
}

// FormatFractionWithOptions formats "completed / total UNIT" honoring SizeUnit and LocaleGrouping.
func FormatFractionWithOptions(completedBytes, totalBytes int64, unitSystem UnitSystem, sizeUnit SizeUnit, precision int, grouping bool) string {
	div, label, isBytes := resolveSizeUnit(totalBytes, unitSystem, sizeUnit)
	if isBytes {
		return fmt.Sprintf("%s / %s %s", FormatIntWithGrouping(completedBytes, grouping), FormatIntWithGrouping(totalBytes, grouping), label)
	}
	compVal := float64(completedBytes) / div
	totVal := float64(totalBytes) / div
	return fmt.Sprintf("%s / %s %s", FormatFloatWithGrouping(compVal, precision, grouping), FormatFloatWithGrouping(totVal, precision, grouping), label)
}

// FormatSpeed formats bytes/sec according to SpeedUnit and precision.
func FormatSpeed(bytesPerSec float64, unit SpeedUnit, precision int) string {
	return FormatSpeedWithGrouping(bytesPerSec, unit, precision, false)
}

// FormatSpeedWithGrouping formats bytes/sec according to SpeedUnit, precision, and LocaleGrouping.
func FormatSpeedWithGrouping(bytesPerSec float64, unit SpeedUnit, precision int, grouping bool) string {
	if math.IsNaN(bytesPerSec) || math.IsInf(bytesPerSec, 0) || bytesPerSec < 0 {
		bytesPerSec = 0
	}
	switch unit {
	case SpeedBs:
		return fmt.Sprintf("%s B/s", FormatFloatWithGrouping(bytesPerSec, 0, grouping))
	case SpeedKiBs:
		return fmt.Sprintf("%s KiB/s", FormatFloatWithGrouping(bytesPerSec/1024.0, precision, grouping))
	case SpeedGiBs:
		return fmt.Sprintf("%s GiB/s", FormatFloatWithGrouping(bytesPerSec/(1024.0*1024.0*1024.0), precision, grouping))
	case SpeedKBs:
		return fmt.Sprintf("%s kB/s", FormatFloatWithGrouping(bytesPerSec/1_000.0, precision, grouping))
	case SpeedMBs:
		return fmt.Sprintf("%s MB/s", FormatFloatWithGrouping(bytesPerSec/1_000_000.0, precision, grouping))
	case SpeedGBs:
		return fmt.Sprintf("%s GB/s", FormatFloatWithGrouping(bytesPerSec/1_000_000_000.0, precision, grouping))
	case SpeedKbps:
		return fmt.Sprintf("%s kbps", FormatFloatWithGrouping(bytesPerSec/125.0, precision, grouping))
	case SpeedMbps:
		return fmt.Sprintf("%s Mbps", FormatFloatWithGrouping(bytesPerSec/125_000.0, precision, grouping))
	case SpeedGbps:
		return fmt.Sprintf("%s Gbps", FormatFloatWithGrouping(bytesPerSec/125_000_000.0, precision, grouping))
	default: // SpeedMiBs
		return fmt.Sprintf("%s MiB/s", FormatFloatWithGrouping(bytesPerSec/(1024.0*1024.0), precision, grouping))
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

// FormatFloatWithGrouping formats a float with precision and optional comma grouping on the integer part.
func FormatFloatWithGrouping(v float64, precision int, grouping bool) string {
	if precision < 0 {
		precision = 0
	}
	s := fmt.Sprintf("%.*f", precision, v)
	if !grouping {
		return s
	}
	dot := strings.IndexByte(s, '.')
	intPart := s
	fracPart := ""
	if dot >= 0 {
		intPart = s[:dot]
		fracPart = s[dot:]
	}
	sign := ""
	if strings.HasPrefix(intPart, "-") {
		sign = "-"
		intPart = intPart[1:]
	}
	if len(intPart) <= 3 {
		return s
	}
	var b strings.Builder
	b.WriteString(sign)
	rem := len(intPart) % 3
	if rem > 0 {
		b.WriteString(intPart[:rem])
		if len(intPart) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(intPart); i += 3 {
		b.WriteString(intPart[i : i+3])
		if i+3 < len(intPart) {
			b.WriteByte(',')
		}
	}
	b.WriteString(fracPart)
	return b.String()
}

// FormatSizeWithOptions formats a byte count honoring SizeUnit and LocaleGrouping.
func FormatSizeWithOptions(bytes int64, unitSystem UnitSystem, sizeUnit SizeUnit, precision int, grouping bool) string {
	div, label, isBytes := resolveSizeUnit(bytes, unitSystem, sizeUnit)
	if isBytes {
		return fmt.Sprintf("%s %s", FormatIntWithGrouping(bytes, grouping), label)
	}
	return fmt.Sprintf("%s %s", FormatFloatWithGrouping(float64(bytes)/div, precision, grouping), label)
}

func resolveSizeUnit(bytes int64, unitSystem UnitSystem, sizeUnit SizeUnit) (div float64, label string, isBytes bool) {
	switch sizeUnit {
	case SizeB:
		return 1, "B", true
	case SizeKiB:
		return 1024, "KiB", false
	case SizeMiB:
		return 1024 * 1024, "MiB", false
	case SizeGiB:
		return 1024 * 1024 * 1024, "GiB", false
	case SizeKB:
		return 1000, "kB", false
	case SizeMB:
		return 1000 * 1000, "MB", false
	case SizeGB:
		return 1000 * 1000 * 1000, "GB", false
	}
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
		return 1, units[0], true
	}
	return math.Pow(base, float64(idx)), units[idx], false
}
