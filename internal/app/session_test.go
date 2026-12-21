package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/transfer"
)

const sampleData = "abcdefghijkL"

type sessionFixture struct {
	mu                                              sync.Mutex
	fault                                           string
	stored                                          string
	creates, probes, refreshes, ids, lookups, sends int
	failed                                          bool
	retryAt                                         time.Time
}

func (s *sessionFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/files/generateIds":
		s.ids++
		fmt.Fprint(w, `{"ids":["f1"]}`)
	case "/files":
		var meta struct{ ID string }
		if json.Unmarshal(body, &meta) != nil || meta.ID != "f1" {
			w.WriteHeader(400)
			return
		}
		if strings.HasPrefix(s.fault, "init") {
			if !s.failed {
				s.failed = true
				if s.fault == "init401" {
					w.WriteHeader(401)
				} else {
					w.WriteHeader(503)
				}
				return
			}
			if s.lookups != 1 {
				w.WriteHeader(400)
				return
			}
		}
		s.creates++
		w.Header().Set("Location", "http://"+r.Host+"/private-session")
	case "/token":
		s.refreshes++
		fmt.Fprint(w, `{"access_token":"renewed","expires_in":3600}`)
	case "/files/f1":
		s.lookups++
		if s.stored != sampleData {
			w.WriteHeader(404)
			return
		}
		fmt.Fprintf(w, `{"id":"f1","parents":["root"],"size":"12","sha256Checksum":"%x"}`, sha256.Sum256([]byte(s.stored)))
	case "/private-session":
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		s.put(w, r, string(body))
	default:
		w.WriteHeader(400)
	}
}

func (s *sessionFixture) put(w http.ResponseWriter, r *http.Request, body string) {
	cr := r.Header.Get("Content-Range")
	if cr == "bytes */12" && body == "" {
		s.probes++
		if time.Now().Before(s.retryAt) {
			w.WriteHeader(400)
			return
		}
		if s.fault == "401" && r.Header.Get("Authorization") != "Bearer renewed" {
			w.WriteHeader(401)
			return
		}
		s.reply(w)
		return
	}
	s.sends++
	start := len(s.stored)
	end := start + len(body)
	if start >= 12 || end > 12 || len(body) == 0 || cr != fmt.Sprintf("bytes %d-%d/12", start, end-1) || sampleData[start:end] != body {
		w.WriteHeader(400)
		return
	}
	if start == 4 && (!s.failed || s.fault == "deny401" || s.fault == "stuck") {
		s.failed = true
		switch s.fault {
		case "before", "partial", "after":
			if s.fault == "partial" {
				s.stored += body[:2]
			}
			if s.fault == "after" {
				s.stored += body
			}
			disconnect(w)
			return
		case "429", "cancel":
			delay := 1
			if s.fault == "cancel" {
				delay = 30
			}
			s.retryAt = time.Now().Add(time.Duration(delay) * time.Second)
			w.Header().Set("Retry-After", fmt.Sprint(delay))
			w.WriteHeader(429)
			return
		case "503":
			w.WriteHeader(503)
			return
		case "401", "deny401":
			w.WriteHeader(401)
			return
		case "permission", "quota", "rate":
			reason := map[string]string{"permission": "insufficientPermissions", "quota": "storageQuotaExceeded", "rate": "userRateLimitExceeded"}[s.fault]
			w.WriteHeader(403)
			fmt.Fprintf(w, `{"error":{"errors":[{"reason":"%s"}],"message":"private-session"}}`, reason)
			return
		case "expired":
			s.stored = ""
			w.WriteHeader(410)
			return
		case "rollback":
			s.stored = ""
			w.WriteHeader(308)
			return
		case "stuck":
			s.reply(w)
			return
		}
	}
	s.stored += body
	if s.fault == "lost" && s.stored == sampleData {
		disconnect(w)
		return
	}
	s.reply(w)
}

func disconnect(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

func (s *sessionFixture) reply(w http.ResponseWriter) {
	if s.stored == sampleData {
		fmt.Fprintf(w, `{"id":"f1","parents":["root"],"size":"12","sha256Checksum":"%x"}`, sha256.Sum256([]byte(s.stored)))
		return
	}
	if len(s.stored) > 0 {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.stored)-1))
	}
	w.WriteHeader(308)
}

func TestUploadSessionReconciliationAndExpiry(t *testing.T) {
	for _, fault := range []string{"init401", "init503", "before", "partial", "after", "lost", "429", "503", "rate", "401", "deny401", "permission", "quota", "expired", "cancel", "rollback", "stuck"} {
		t.Run(fault, func(t *testing.T) {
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
						case transfer.StateRetryWaiting:
							if fault == "cancel" {
								// Active 30s 429 cooldown blocks remote DELETE until the 10s abortCtx times out;
								// local cancellation still succeeds and preserves EncryptedSessionURI.
								if err := a.CancelJob(v.ID); err == nil || !strings.Contains(err.Error(), "remote cleanup failed") {
									t.Fatalf("CancelJob during 30s 429 cooldown = %v, want remote cleanup failed", err)
								}
							}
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
			j := wait()
			if fault == "expired" {
				if j.State != transfer.StateActionRequired || j.ConfirmedOffset != 4 || a.ResumeJob(v.ID) == nil {
					t.Fatal("expiry lost checkpoint or allowed ordinary resume")
				}
				fixture.mu.Lock()
				checked := fixture.lookups > 0 && fixture.creates == 1
				fixture.mu.Unlock()
				if !checked {
					t.Fatal("expired session missing ID reconciliation")
				}
				must(t, a.RestartExpiredUpload(v.ID))
				j = wait()
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			t.Logf("state=%s offset=%d ids=%d creates=%d probes=%d sends=%d refreshes=%d", j.State, j.ConfirmedOffset, fixture.ids, fixture.creates, fixture.probes, fixture.sends, fixture.refreshes)
			creates := 1
			if fault == "expired" {
				creates = 2
				if fixture.lookups < 2 {
					t.Error("restart skipped ID check")
				}
			}
			if fixture.creates != creates || fixture.ids != 1 || fixture.sends > 10 {
				t.Error("unbounded retries or duplicate creation")
			}
			switch fault {
			case "before", "partial", "after", "lost", "429", "503", "rate", "init503", "cancel":
				if j.RetryCount != 1 {
					t.Errorf("durable retry count = %d, want 1", j.RetryCount)
				}
			}
			if fault == "init401" || fault == "401" || fault == "deny401" {
				if fixture.refreshes != 1 {
					t.Error("expected one forced refresh")
				}
			}
			switch fault {
			case "permission", "quota", "deny401":
				category := map[string]string{"permission": "permission", "quota": "quota", "deny401": "auth_required"}[fault]
				if j.State != transfer.StateActionRequired || j.ErrorCategory != category || j.ConfirmedOffset != 4 {
					t.Error("wrong permanent failure classification")
				}
				if fault != "deny401" && fixture.sends != 2 {
					t.Error("permanent error retried")
				}
			case "cancel":
				if j.State != transfer.StateCancelled || fixture.probes != 0 || fixture.sends != 2 || len(j.EncryptedSessionURI) == 0 {
					t.Error("backoff was not cancelled or cleanup evidence was lost")
				}
			case "stuck":
				if j.State != transfer.StateFailedRecoverable || j.ConfirmedOffset != 4 {
					t.Error("no-progress loop not bounded")
				}
			default:
				if j.State != transfer.StateCompleted || j.ConfirmedOffset != 12 || fixture.stored != sampleData {
					t.Error("session did not recover contiguous payload")
				}
				if !strings.HasPrefix(fault, "init") && fault != "expired" && fixture.probes < 1 {
					t.Error("missing empty probe")
				}
			}
		})
	}
}
