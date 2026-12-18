package metrics

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestStalledSpeedResetsToZero(t *testing.T) {
	now := time.Unix(0, 0)
	e := NewSpeedEstimator(time.Second, func() time.Time { return now })
	e.Record(0)
	now = now.Add(500 * time.Millisecond)
	e.Record(200)
	if e.BytesPerSecond() != 400 {
		t.Fatal("missing speed")
	}
	now = now.Add(2 * time.Second)
	if got := e.BytesPerSecond(); got != 0 {
		t.Errorf("stalled speed = %v", got)
	}
}

func TestNumericBoundsAvoidInfAndNaN(t *testing.T) {
	if got := FormatETA(1, 1e6, "hhmmss"); got != "00:00:01" {
		t.Errorf("positive remaining time rounded to %q", got)
	}
	if got := FormatETA(1<<60, 1, "hhmmss"); got != "—" {
		t.Errorf("overflowing ETA = %q", got)
	}
	for _, n := range []float64{math.NaN(), math.Inf(1), math.MaxFloat64, -1} {
		got := FormatSpeed(n, SpeedMbps, 2)
		if strings.ContainsAny(got, "+-") || strings.Contains(got, "NaN") || strings.Contains(got, "Inf") {
			t.Errorf("invalid speed %q", got)
		}
	}
}
