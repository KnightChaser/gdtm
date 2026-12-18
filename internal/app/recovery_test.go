package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestExplicitRetryAfterExternalErrors(t *testing.T) {
	for _, fault := range []string{"deny401", "permission", "quota"} {
		for _, expired := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/expired=%t", fault, expired), func(t *testing.T) {
				a, _ := newTestApp(t)
				fixture := &sessionFixture{fault: fault}
				server := httptest.NewServer(fixture)
				t.Cleanup(server.Close)
				a.driveCli.BaseURL = server.URL
				a.driveCli.UploadBaseURL = server.URL
				ctx := context.Background()
				must(t, a.store.SaveSecret(ctx, "oauth_client_config", []byte(fmt.Sprintf(`{"client_id":"test","token_uri":"%s/token"}`, server.URL))))
				must(t, a.store.SaveSecret(ctx, "oauth_token", []byte(`{"access_token":"test","refresh_token":"test"}`)))
				a.prefs.ChunkSizeBytes = 4
				a.ctx = ctx
				states := make(chan string, 100)
				a.emit = func(_ context.Context, _ string, args ...any) {
					b, err := json.Marshal(args[0])
					var event struct{ State string }
					if err != nil || json.Unmarshal(b, &event) != nil {
						t.Error("invalid event")
						return
					}
					states <- event.State
				}
				src := filepath.Join(t.TempDir(), "upload.bin")
				must(t, os.WriteFile(src, []byte(sampleData), 0600))
				v, err := a.EnqueueUpload(src, "root")
				must(t, err)
				wait := func() *transfer.Job {
					deadline := time.After(12 * time.Second)
					for {
						select {
						case state := <-states:
							switch transfer.State(state) {
							case transfer.StateCompleted, transfer.StateCancelled, transfer.StateActionRequired, transfer.StateFailedRecoverable:
								j, e := a.store.GetJob(ctx, transfer.JobID(v.ID))
								must(t, e)
								if strings.Contains(j.SanitizedError, "private-session") {
									t.Error("session leaked")
								}
								return j
							}
						case <-deadline:
							t.Fatal("retry failed to terminate")
						}
					}
				}

				category := map[string]string{"deny401": "auth_required", "permission": "permission", "quota": "quota"}[fault]
				original := wait()
				checkBlocked := func(j *transfer.Job) {
					t.Helper()
					if j.State != transfer.StateActionRequired || j.ErrorCategory != category || j.ConfirmedOffset != 4 || j.RemoteFileID != original.RemoteFileID || j.ID != original.ID || !bytes.Equal(j.EncryptedSessionURI, original.EncryptedSessionURI) {
						t.Fatalf("unexpected recovery state: %s category=%s offset=%d", j.State, j.ErrorCategory, j.ConfirmedOffset)
					}
				}
				checkBlocked(original)
				if len(original.EncryptedSessionURI) == 0 || original.RemoteFileID == "" {
					t.Fatal("missing durable session or remote ID")
				}
				must(t, a.store.SaveSecret(ctx, "oauth_account", []byte("{\"ID\":\"wrong\"}")))
				if a.ResumeJob(v.ID) == nil {
					t.Fatal("wrong account accepted")
				}
				must(t, a.store.SaveSecret(ctx, "oauth_account", []byte("{\"ID\":\"a1\"}")))
				must(t, a.store.SaveSecret(ctx, "oauth_token", []byte("{\"access_token\":\"reauthenticated\",\"refresh_token\":\"test\"}")))
				current, e := a.store.GetJob(ctx, transfer.JobID(v.ID))
				must(t, e)
				checkBlocked(current)
				fixture.mu.Lock()
				fixture.failed = false
				fixture.mu.Unlock()
				must(t, a.ResumeJob(v.ID))
				checkBlocked(wait())
				fixture.mu.Lock()
				fixture.fault = ""
				if expired {
					fixture.fault = "expired"
					fixture.failed = false
				}
				fixture.mu.Unlock()
				must(t, a.ResumeJob(v.ID))
				current = wait()
				if expired {
					if current.State != transfer.StateActionRequired || current.ErrorCategory != "session_expired" || current.ConfirmedOffset != 4 {
						t.Fatal("expiry bypassed approval or lost offset")
					}
					if a.ResumeJob(v.ID) == nil {
						t.Fatal("expiry allowed ordinary resume")
					}
					must(t, a.RestartExpiredUpload(v.ID))
					current = wait()
				}
				if current.State != transfer.StateCompleted || current.ConfirmedOffset != 12 || current.RemoteFileID != original.RemoteFileID {
					t.Fatal("recovery changed identity or failed completion")
				}
				fixture.mu.Lock()
				defer fixture.mu.Unlock()
				expectedCreates := 1
				if expired {
					expectedCreates = 2
				}
				if fixture.ids != 1 || fixture.creates != expectedCreates || fixture.probes < 2 || fixture.stored != sampleData || fixture.sends > 10 {
					t.Fatal("recovery skipped reconciliation, duplicated creation, or looped")
				}
				t.Logf("category=%s expired=%t offset=4->12 ids=%d creates=%d probes=%d sends=%d", category, expired, fixture.ids, fixture.creates, fixture.probes, fixture.sends)

			})
		}
	}
}

func TestProtectedActionRequiredCategoriesRejectResume(t *testing.T) {
	for _, category := range []string{"source_changed", "checksum_mismatch", "checksum_missing", "secret_error", "remote_changed", "session_expired"} {
		t.Run(category, func(t *testing.T) {
			a, _ := newTestApp(t)
			ctx := context.Background()
			j := &transfer.Job{ID: "protected", AccountID: "a1", Direction: transfer.DirectionUpload, State: transfer.StateActionRequired, ErrorCategory: category, TotalBytes: 12, ConfirmedOffset: 4}
			must(t, a.store.CreateJob(ctx, j))
			if a.ResumeJob(string(j.ID)) == nil {
				t.Fatal("protected category resumed")
			}
			saved, err := a.store.GetJob(ctx, j.ID)
			must(t, err)
			if saved.State != j.State || saved.ErrorCategory != category || saved.ConfirmedOffset != 4 {
				t.Fatal("rejected resume changed checkpoint")
			}
		})
	}
}
