package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

func TestVerifiedPartPublication(t *testing.T) {
	ctx := context.Background()
	origA := []byte("ORIGINAL-FILE-A!")
	payload := []byte("VERIFIED-PART-B!")
	tamper := []byte("EVIL-SAME-SIZE!!") // exact same length as payload (16 bytes)
	wantDigest := fmt.Sprintf("%x", sha256.Sum256(payload))

	srv := newRC01DriveServer(payload)
	defer srv.Close()

	for _, allowReplace := range []bool{false, true} {
		policyName := "no_replace"
		publishGate := "after_intent"
		if allowReplace {
			policyName = "replace"
			publishGate = "after_displace_a"
		}

		t.Run(policyName, func(t *testing.T) {
			// 1. Competing same-size in-place write during verify, after hash, and immediately before publish.
			for _, gate := range []string{"during_verify", "after_hash", publishGate} {
				t.Run("InPlaceWrite_"+gate, func(t *testing.T) {
					dir := t.TempDir()
					dlDir := filepath.Join(dir, "dl")
					if err := os.MkdirAll(dlDir, 0o755); err != nil {
						t.Fatal(err)
					}
					target := filepath.Join(dlDir, "report.txt")
					if allowReplace {
						if err := os.WriteFile(target, origA, 0o600); err != nil {
							t.Fatal(err)
						}
					}

					a := reopenRC01App(t, filepath.Join(dir, "db.sqlite"))
					defer Shutdown(a, ctx)
					a.driveCli.BaseURL = srv.URL
					a.driveCli.UploadBaseURL = srv.URL
					publishSyntheticAccount(t, a, "principal-A", "tok-A")

					var writeDenied atomic.Bool
					a.mu.Lock()
					a.onDownloadFinalizeStep = func(id transfer.JobID, step string) {
						if step != gate {
							return
						}
						j, err := a.store.GetJob(ctx, id)
						if err != nil {
							return
						}
						f, werr := os.OpenFile(j.PartPath, os.O_WRONLY, 0)
						if werr != nil {
							writeDenied.Store(true)
							return
						}
						_, _ = f.WriteAt(tamper, 0)
						_ = f.Close()
					}
					a.mu.Unlock()

					var jv JobView
					var err error
					if allowReplace {
						c, cerr := a.CheckDownloadConflict(dlDir, "report.txt")
						if cerr != nil || !c.Exists || c.ApprovalToken == "" {
							t.Fatalf("CheckDownloadConflict() = %+v err=%v", c, cerr)
						}
						jv, err = a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken)
					} else {
						jv, err = a.EnqueueDownload("rf-rc01", dlDir)
					}
					if err != nil {
						t.Fatal(err)
					}

					waitUntil(t, 5*time.Second, "job to finish", func() bool {
						j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
						return gerr == nil && (j.State == transfer.StateCompleted || j.State == transfer.StateActionRequired) && !a.manager.HasRunnable()
					})
					if !writeDenied.Load() {
						t.Fatalf("competing in-place write at %s was NOT denied by protected handle", gate)
					}

					// Independently reopen published output and verify SHA-256 matches fixture.
					gotBytes, err := os.ReadFile(target)
					if err != nil {
						t.Fatalf("ReadFile(target) = %v", err)
					}
					sum := sha256.Sum256(gotBytes)
					if hex.EncodeToString(sum[:]) != wantDigest {
						t.Fatalf("published digest = %x, want %s (data=%q)", sum, wantDigest, string(gotBytes))
					}
					if stats := a.GetLifetimeStats(); stats.TotalFiles != 1 {
						t.Fatalf("TotalFiles = %d, want 1", stats.TotalFiles)
					}
					// Verify protected handle was released cleanly by renaming target after completion.
					moved := target + ".released-check"
					if err := os.Rename(target, moved); err != nil {
						t.Fatalf("target handle still held after completion: %v", err)
					}
				})
			}

			// 2. Competing rename-and-swap after hash and immediately before publish.
			for _, gate := range []string{"after_hash", publishGate} {
				t.Run("RenameSwap_"+gate, func(t *testing.T) {
					dir := t.TempDir()
					dlDir := filepath.Join(dir, "dl")
					if err := os.MkdirAll(dlDir, 0o755); err != nil {
						t.Fatal(err)
					}
					target := filepath.Join(dlDir, "report.txt")
					if allowReplace {
						if err := os.WriteFile(target, origA, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					evil := filepath.Join(dlDir, "evil.tmp")
					if err := os.WriteFile(evil, tamper, 0o600); err != nil {
						t.Fatal(err)
					}

					a := reopenRC01App(t, filepath.Join(dir, "db.sqlite"))
					defer Shutdown(a, ctx)
					a.driveCli.BaseURL = srv.URL
					a.driveCli.UploadBaseURL = srv.URL
					publishSyntheticAccount(t, a, "principal-A", "tok-A")

					var swapDenied atomic.Bool
					a.mu.Lock()
					a.onDownloadFinalizeStep = func(id transfer.JobID, step string) {
						if step != gate {
							return
						}
						j, err := a.store.GetJob(ctx, id)
						if err != nil {
							return
						}
						if rerr := os.Rename(j.PartPath, j.PartPath+".stolen"); rerr != nil {
							swapDenied.Store(true)
							return
						}
						_ = os.Rename(evil, j.PartPath)
					}
					a.mu.Unlock()

					var jv JobView
					var err error
					if allowReplace {
						c, _ := a.CheckDownloadConflict(dlDir, "report.txt")
						jv, err = a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken)
					} else {
						jv, err = a.EnqueueDownload("rf-rc01", dlDir)
					}
					if err != nil {
						t.Fatal(err)
					}
					waitUntil(t, 5*time.Second, "job to finish", func() bool {
						j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
						if gerr == nil && j.State != transfer.StateQueued && j.State != transfer.StatePreparing && j.State != transfer.StateTransferring && j.State != transfer.StateVerifying && !a.manager.HasRunnable() {
							if j.State != transfer.StateCompleted {
								t.Fatalf("unexpected state = %s (%s: %s) swapDenied=%v", j.State, j.ErrorCategory, j.SanitizedError, swapDenied.Load())
							}
							return true
						}
						return false
					})
					if !swapDenied.Load() {
						t.Fatalf("competing rename-and-swap at %s was NOT denied by protected handle", gate)
					}
					gotBytes, err := os.ReadFile(target)
					if err != nil || string(gotBytes) != string(payload) {
						t.Fatalf("published bytes = %q err=%v, want %q", string(gotBytes), err, string(payload))
					}
				})
			}

			// 3. Competing hard link created during/after hashing must cause publication to safely fail.
			t.Run("HardLinkAfterHashFailsSafely", func(t *testing.T) {
				dir := t.TempDir()
				dlDir := filepath.Join(dir, "dl")
				if err := os.MkdirAll(dlDir, 0o755); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dlDir, "report.txt")
				if allowReplace {
					if err := os.WriteFile(target, origA, 0o600); err != nil {
						t.Fatal(err)
					}
				}

				a := reopenRC01App(t, filepath.Join(dir, "db.sqlite"))
				defer Shutdown(a, ctx)
				a.driveCli.BaseURL = srv.URL
				a.driveCli.UploadBaseURL = srv.URL
				publishSyntheticAccount(t, a, "principal-A", "tok-A")

				linkPath := filepath.Join(dlDir, "hardlink-alias.bin")
				a.mu.Lock()
				a.onDownloadFinalizeStep = func(id transfer.JobID, step string) {
					if step != "after_hash" {
						return
					}
					if j, err := a.store.GetJob(ctx, id); err == nil {
						if lerr := os.Link(j.PartPath, linkPath); lerr != nil {
							t.Errorf("os.Link(%s, %s) failed: %v", j.PartPath, linkPath, lerr)
						}
					}
				}
				a.mu.Unlock()

				var jv JobView
				var err error
				if allowReplace {
					c, _ := a.CheckDownloadConflict(dlDir, "report.txt")
					jv, err = a.EnqueueDownloadWithPolicy("rf-rc01", dlDir, "replace", c.ApprovalToken)
				} else {
					jv, err = a.EnqueueDownload("rf-rc01", dlDir)
				}
				if err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 5*time.Second, "hard-linked part to fail safely", func() bool {
					j, gerr := a.store.GetJob(ctx, transfer.JobID(jv.ID))
					return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
				})
				if allowReplace {
					// Original A must remain untouched (source protection verified BEFORE displacing A).
					gotA, err := os.ReadFile(target)
					if err != nil || string(gotA) != string(origA) {
						t.Fatalf("original A corrupted after hard-link abort: %q err=%v", string(gotA), err)
					}
				} else {
					if _, err := os.Lstat(target); err == nil {
						t.Fatal("target was published despite hard-linked .part")
					}
				}
				if stats := a.GetLifetimeStats(); stats.TotalFiles != 0 {
					t.Fatalf("TotalFiles = %d, want 0", stats.TotalFiles)
				}
			})

			// 4. Pre-existing writable handle held open before verification starts must fail safely.
			t.Run("PreExistingWritableHandleFailsSafely", func(t *testing.T) {
				dir := t.TempDir()
				dlDir := filepath.Join(dir, "dl")
				if err := os.MkdirAll(dlDir, 0o755); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dlDir, "report.txt")
				if allowReplace {
					if err := os.WriteFile(target, origA, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				jobID := transfer.JobID("pre-locked-part")
				part := platform.PartFilePath(target, string(jobID))
				if err := os.WriteFile(part, payload, 0o600); err != nil {
					t.Fatal(err)
				}
				partID, err := platform.StablePathIdentity(part)
				if err != nil {
					t.Fatal(err)
				}
				// Hold a competing writable handle open BEFORE verification begins.
				writer, err := os.OpenFile(part, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Close()

				a := reopenRC01App(t, filepath.Join(dir, "db.sqlite"))
				defer Shutdown(a, ctx)
				a.driveCli.BaseURL = srv.URL
				a.driveCli.UploadBaseURL = srv.URL
				publishSyntheticAccount(t, a, "principal-A", "tok-A")

				now := time.Now().UTC()
				job := &transfer.Job{
					ID: jobID, Direction: transfer.DirectionDownload, AccountID: "principal-A",
					RemoteFileID: "rf-rc01", RemoteVersion: "1", LocalPath: target, PartPath: part,
					LocalFileIdentity: partID, OriginalName: "report.txt",
					ConfirmedOffset: int64(len(payload)), TotalBytes: int64(len(payload)),
					ChunkSize: int64(len(payload)), State: transfer.StatePaused,
					CreatedAt: now, UpdatedAt: now,
				}
				if err := a.store.CreateJob(ctx, job); err != nil {
					t.Fatal(err)
				}
				if err := a.ResumeJob(string(jobID)); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 5*time.Second, "pre-existing writer to fail safely", func() bool {
					j, gerr := a.store.GetJob(ctx, jobID)
					return gerr == nil && j.State == transfer.StateActionRequired && !a.manager.HasRunnable()
				})
				if stats := a.GetLifetimeStats(); stats.TotalFiles != 0 {
					t.Fatalf("TotalFiles = %d, want 0", stats.TotalFiles)
				}
			})
		})
	}
}
