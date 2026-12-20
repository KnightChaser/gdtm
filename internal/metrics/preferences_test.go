package metrics

import (
	"encoding/json"
	"testing"
)

func TestPreferencesBatchDownloadConflictPolicyValidation(t *testing.T) {
	for _, valid := range []string{"", "rename", "skip", "replace"} {
		p := DefaultPreferences()
		p.BatchDownloadConflictPolicy = valid
		if err := p.Validate(); err != nil {
			t.Fatalf("Validate(%q) = %v, want nil", valid, err)
		}
	}
	p := DefaultPreferences()
	p.BatchDownloadConflictPolicy = "overwrite-all"
	if err := p.Validate(); err == nil {
		t.Fatalf("Validate(invalid) = nil, want error")
	}
}

func TestConcurrencyAndRetryPreferencesValidationAndRoundTrip(t *testing.T) {
	p := DefaultPreferences()
	p.MaxConcurrentFiles = 1
	p.ParallelFileMaxMiB = 1
	p.MaxRequestRetries = 0
	p.RetryBaseSeconds = 1
	p.RetryCapSeconds = 1
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate(min bounds) = %v", err)
	}

	p.MaxConcurrentFiles = 16
	p.ParallelFileMaxMiB = 64
	p.MaxRequestRetries = 8
	p.RetryBaseSeconds = 10
	p.RetryCapSeconds = 300
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate(max bounds) = %v", err)
	}
	if p.ParallelFileMaxBytes() != 64<<20 {
		t.Fatalf("ParallelFileMaxBytes() = %d, want %d", p.ParallelFileMaxBytes(), int64(64<<20))
	}

	invalidCases := []func(*Preferences){
		func(x *Preferences) { x.MaxConcurrentFiles = 0 },
		func(x *Preferences) { x.MaxConcurrentFiles = 17 },
		func(x *Preferences) { x.ParallelFileMaxMiB = 0 },
		func(x *Preferences) { x.ParallelFileMaxMiB = 65 },
		func(x *Preferences) { x.MaxRequestRetries = -1 },
		func(x *Preferences) { x.MaxRequestRetries = 9 },
		func(x *Preferences) { x.RetryBaseSeconds = 0 },
		func(x *Preferences) { x.RetryBaseSeconds = 11 },
		func(x *Preferences) { x.RetryCapSeconds = 0 },
		func(x *Preferences) { x.RetryCapSeconds = 301 },
		func(x *Preferences) { x.RetryBaseSeconds = 5; x.RetryCapSeconds = 4 },
	}
	for i, mutate := range invalidCases {
		bad := DefaultPreferences()
		mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Fatalf("case %d: Validate() = nil, want error", i)
		}
	}

	// Explicit zero retries must survive JSON round-trip.
	zero := DefaultPreferences()
	zero.MaxRequestRetries = 0
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("Marshal() = %v", err)
	}
	reloaded := DefaultPreferences()
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatalf("Unmarshal() = %v", err)
	}
	if reloaded.MaxRequestRetries != 0 {
		t.Fatalf("MaxRequestRetries after round-trip = %d, want 0", reloaded.MaxRequestRetries)
	}
}
