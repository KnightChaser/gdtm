package metrics

import "testing"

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
