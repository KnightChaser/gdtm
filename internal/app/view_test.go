package app

import (
	"strings"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestFormatJobSessionWarning(t *testing.T) {
	a := NewApp()
	now := time.Now()
	fourDaysAgo := now.Add(-4 * 24 * time.Hour)
	fiveDaysAgo := now.Add(-(5*24 + 1) * time.Hour)
	sevenDaysAgo := now.Add(-(7*24 + 1) * time.Hour)
	eightDaysAgo := now.Add(-8 * 24 * time.Hour)

	cases := []struct {
		name     string
		job      transfer.Job
		wantText string
	}{
		{
			name: "paused upload under 5 days has no warning",
			job: transfer.Job{
				ID: "j1", Direction: transfer.DirectionUpload, State: transfer.StatePaused,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &fourDaysAgo,
			},
			wantText: "",
		},
		{
			name: "paused upload >= 5 days warns nearing 7-day limit",
			job: transfer.Job{
				ID: "j2", Direction: transfer.DirectionUpload, State: transfer.StatePaused,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &fiveDaysAgo,
			},
			wantText: "nearing 7-day",
		},
		{
			name: "paused upload >= 7 days warns may have expired",
			job: transfer.Job{
				ID: "j3", Direction: transfer.DirectionUpload, State: transfer.StatePaused,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &sevenDaysAgo,
			},
			wantText: "may have expired",
		},
		{
			name: "active transferring upload has no warning",
			job: transfer.Job{
				ID: "j4", Direction: transfer.DirectionUpload, State: transfer.StateTransferring,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &eightDaysAgo,
			},
			wantText: "",
		},
		{
			name: "completed upload has no warning",
			job: transfer.Job{
				ID: "j5", Direction: transfer.DirectionUpload, State: transfer.StateCompleted,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &eightDaysAgo,
			},
			wantText: "",
		},
		{
			name: "paused download has no warning",
			job: transfer.Job{
				ID: "j6", Direction: transfer.DirectionDownload, State: transfer.StatePaused,
				TotalBytes: 100, ChunkSize: 10, SessionLastActiveAt: &eightDaysAgo,
			},
			wantText: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := a.formatJob(&tc.job, transfer.Activity{})
			if tc.wantText == "" {
				if view.SessionWarning != "" {
					t.Fatalf("got SessionWarning=%q, want empty", view.SessionWarning)
				}
				return
			}
			if !strings.Contains(view.SessionWarning, tc.wantText) {
				t.Fatalf("got SessionWarning=%q, want substring %q", view.SessionWarning, tc.wantText)
			}
		})
	}
}
