package app

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KnightChaser/gdtm/internal/platform"
	"github.com/KnightChaser/gdtm/internal/transfer"
)

// registryRefModel is a simple brute-force reference model for verifying
// pathRegistry's forward and reverse indexes under randomized operations.
type registryRefModel struct {
	targets map[string]transfer.JobID
	parts   map[string]transfer.JobID
	uploads map[string]map[transfer.JobID]struct{}
}

func newRegistryRefModel() *registryRefModel {
	return &registryRefModel{
		targets: make(map[string]transfer.JobID),
		parts:   make(map[string]transfer.JobID),
		uploads: make(map[string]map[transfer.JobID]struct{}),
	}
}

func (m *registryRefModel) checkDownloadCollision(jobID transfer.JobID, key string) bool {
	if key == "" {
		return false
	}
	if owner, ok := m.targets[key]; ok && owner != jobID {
		return true
	}
	if owner, ok := m.parts[key]; ok && owner != jobID {
		return true
	}
	if owners, ok := m.uploads[key]; ok {
		for owner := range owners {
			if owner != jobID {
				return true
			}
		}
	}
	return false
}

func (m *registryRefModel) checkUploadCollision(jobID transfer.JobID, key string) bool {
	if key == "" {
		return false
	}
	if owner, ok := m.targets[key]; ok && owner != jobID {
		return true
	}
	if owner, ok := m.parts[key]; ok && owner != jobID {
		return true
	}
	return false
}

func (m *registryRefModel) reserveUpload(jobID transfer.JobID, key string) bool {
	if m.checkUploadCollision(jobID, key) {
		return false
	}
	if m.uploads[key] == nil {
		m.uploads[key] = make(map[transfer.JobID]struct{})
	}
	m.uploads[key][jobID] = struct{}{}
	return true
}

func (m *registryRefModel) reserveDownload(jobID transfer.JobID, targetKey, partKey string) bool {
	if targetKey != "" && targetKey == partKey {
		return false
	}
	if m.checkDownloadCollision(jobID, targetKey) || m.checkDownloadCollision(jobID, partKey) {
		return false
	}
	if targetKey != "" {
		m.targets[targetKey] = jobID
	}
	if partKey != "" {
		m.parts[partKey] = jobID
	}
	return true
}

func (m *registryRefModel) releaseTarget(jobID transfer.JobID) {
	for k, owner := range m.targets {
		if owner == jobID {
			delete(m.targets, k)
		}
	}
}

func (m *registryRefModel) release(jobID transfer.JobID) {
	m.releaseTarget(jobID)
	for k, owner := range m.parts {
		if owner == jobID {
			delete(m.parts, k)
		}
	}
	for k, owners := range m.uploads {
		delete(owners, jobID)
		if len(owners) == 0 {
			delete(m.uploads, k)
		}
	}
}

func assertRegistryInvariants(t *testing.T, step string, r *pathRegistry, ref *registryRefModel) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()

	// 1. Forward <-> reverse agreement inside pathRegistry.
	if len(r.downloadTargets) != len(r.targetInfos) {
		t.Fatalf("%s: len(downloadTargets)=%d != len(targetInfos)=%d", step, len(r.downloadTargets), len(r.targetInfos))
	}
	if len(r.partPaths) != len(r.partInfos) {
		t.Fatalf("%s: len(partPaths)=%d != len(partInfos)=%d", step, len(r.partPaths), len(r.partInfos))
	}
	if len(r.uploadSources) != len(r.uploadInfos) {
		t.Fatalf("%s: len(uploadSources)=%d != len(uploadInfos)=%d", step, len(r.uploadSources), len(r.uploadInfos))
	}

	for k, owner := range r.downloadTargets {
		if _, ok := r.targetInfos[k]; !ok {
			t.Fatalf("%s: target %q missing from targetInfos", step, k)
		}
		owned := r.byJob[owner]
		if owned == nil || !containsStr(owned.targets, k) {
			t.Fatalf("%s: target %q owned by %q missing from reverse index", step, k, owner)
		}
	}
	for k, owner := range r.partPaths {
		if _, ok := r.partInfos[k]; !ok {
			t.Fatalf("%s: part %q missing from partInfos", step, k)
		}
		owned := r.byJob[owner]
		if owned == nil || !containsStr(owned.parts, k) {
			t.Fatalf("%s: part %q owned by %q missing from reverse index", step, k, owner)
		}
	}
	for k, owners := range r.uploadSources {
		if len(owners) == 0 {
			t.Fatalf("%s: empty uploadSources owner set for %q", step, k)
		}
		if _, ok := r.uploadInfos[k]; !ok {
			t.Fatalf("%s: upload %q missing from uploadInfos", step, k)
		}
		for owner := range owners {
			owned := r.byJob[owner]
			if owned == nil || !containsStr(owned.uploads, k) {
				t.Fatalf("%s: upload %q owned by %q missing from reverse index", step, k, owner)
			}
		}
	}

	for jobID, owned := range r.byJob {
		if owned == nil || (len(owned.targets) == 0 && len(owned.parts) == 0 && len(owned.uploads) == 0) {
			t.Fatalf("%s: stale empty byJob entry for %q", step, jobID)
		}
		seenT := make(map[string]bool, len(owned.targets))
		for _, k := range owned.targets {
			if seenT[k] {
				t.Fatalf("%s: duplicate target key %q in byJob[%q]", step, k, jobID)
			}
			seenT[k] = true
			if r.downloadTargets[k] != jobID {
				t.Fatalf("%s: byJob[%q].targets has %q but downloadTargets owner=%q", step, jobID, k, r.downloadTargets[k])
			}
		}
		seenP := make(map[string]bool, len(owned.parts))
		for _, k := range owned.parts {
			if seenP[k] {
				t.Fatalf("%s: duplicate part key %q in byJob[%q]", step, k, jobID)
			}
			seenP[k] = true
			if r.partPaths[k] != jobID {
				t.Fatalf("%s: byJob[%q].parts has %q but partPaths owner=%q", step, jobID, k, r.partPaths[k])
			}
		}
		seenU := make(map[string]bool, len(owned.uploads))
		for _, k := range owned.uploads {
			if seenU[k] {
				t.Fatalf("%s: duplicate upload key %q in byJob[%q]", step, k, jobID)
			}
			seenU[k] = true
			if _, ok := r.uploadSources[k][jobID]; !ok {
				t.Fatalf("%s: byJob[%q].uploads has %q but uploadSources lacks owner", step, jobID, k)
			}
		}
	}

	if ref == nil {
		return
	}

	// 2. Agreement with the simple reference model.
	if len(r.downloadTargets) != len(ref.targets) {
		t.Fatalf("%s: targets len=%d, ref=%d", step, len(r.downloadTargets), len(ref.targets))
	}
	for k, owner := range ref.targets {
		if r.downloadTargets[k] != owner {
			t.Fatalf("%s: target %q owner=%q, ref=%q", step, k, r.downloadTargets[k], owner)
		}
	}
	if len(r.partPaths) != len(ref.parts) {
		t.Fatalf("%s: parts len=%d, ref=%d", step, len(r.partPaths), len(ref.parts))
	}
	for k, owner := range ref.parts {
		if r.partPaths[k] != owner {
			t.Fatalf("%s: part %q owner=%q, ref=%q", step, k, r.partPaths[k], owner)
		}
	}
	if len(r.uploadSources) != len(ref.uploads) {
		t.Fatalf("%s: uploads len=%d, ref=%d", step, len(r.uploadSources), len(ref.uploads))
	}
	for k, owners := range ref.uploads {
		gotOwners := r.uploadSources[k]
		if len(gotOwners) != len(owners) {
			t.Fatalf("%s: upload %q owners len=%d, ref=%d", step, k, len(gotOwners), len(owners))
		}
		for owner := range owners {
			if _, ok := gotOwners[owner]; !ok {
				t.Fatalf("%s: upload %q missing owner %q", step, k, owner)
			}
		}
	}
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func TestRegistryBidirectionalInvariant(t *testing.T) {
	dir := t.TempDir()
	const numPaths = 12
	const numJobs = 20

	paths := make([]string, numPaths)
	keys := make([]string, numPaths)
	for i := 0; i < numPaths; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file-%02d.dat", i))
		paths[i] = p
		res, err := resolvePathIdentity(p)
		if err != nil {
			t.Fatalf("resolvePathIdentity(%q) = %v", p, err)
		}
		keys[i] = res.key
	}

	r := newPathRegistry()
	ref := newRegistryRefModel()
	rng := rand.New(rand.NewSource(20261221))

	for step := 0; step < 500; step++ {
		jobID := transfer.JobID(fmt.Sprintf("job-%02d", rng.Intn(numJobs)))
		pathIdx := rng.Intn(numPaths)
		op := rng.Intn(6)

		switch op {
		case 0, 1: // ReserveUpload (shared sources allowed)
			err := r.ReserveUpload(jobID, paths[pathIdx])
			ok := ref.reserveUpload(jobID, keys[pathIdx])
			if (err == nil) != ok {
				t.Fatalf("step %d ReserveUpload(%s, %d): err=%v, refOK=%v", step, jobID, pathIdx, err, ok)
			}
		case 2: // ReserveDownload
			partPath := platform.PartFilePath(paths[pathIdx], string(jobID))
			partRes, err := resolvePathIdentity(partPath)
			if err != nil {
				t.Fatalf("resolvePathIdentity(%q) = %v", partPath, err)
			}
			err = r.ReserveDownload(jobID, paths[pathIdx], partPath)
			ok := ref.reserveDownload(jobID, keys[pathIdx], partRes.key)
			if (err == nil) != ok {
				t.Fatalf("step %d ReserveDownload(%s, %d): err=%v, refOK=%v", step, jobID, pathIdx, err, ok)
			}
		case 3: // ReleaseTarget (preserves .part cleanup intent)
			r.ReleaseTarget(jobID)
			ref.releaseTarget(jobID)
		case 4: // Release (including duplicate release)
			r.Release(jobID)
			r.Release(jobID) // idempotent duplicate release
			ref.release(jobID)
		case 5: // RecordConflict + Release
			r.RecordConflict(jobID, "simulated conflict")
			if r.ConflictReason(jobID) == "" {
				t.Fatalf("step %d RecordConflict did not persist", step)
			}
			r.Release(jobID)
			ref.release(jobID)
			if r.ConflictReason(jobID) != "" {
				t.Fatalf("step %d Release did not clear conflict", step)
			}
		}
		assertRegistryInvariants(t, fmt.Sprintf("step-%d", step), r, ref)
	}

	// Verify shared upload source preservation explicitly.
	sharedPath := filepath.Join(dir, "shared.bin")
	if err := os.WriteFile(sharedPath, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	sr := newPathRegistry()
	if err := sr.ReserveUpload("u1", sharedPath); err != nil {
		t.Fatalf("ReserveUpload(u1) = %v", err)
	}
	if err := sr.ReserveUpload("u2", sharedPath); err != nil {
		t.Fatalf("ReserveUpload(u2) = %v", err)
	}
	sr.Release("u1")
	if !sr.IsTargetReserved(sharedPath) {
		t.Fatal("releasing u1 removed shared upload reservation still held by u2")
	}
	assertRegistryInvariants(t, "shared-after-u1", sr, nil)
	sr.Release("u2")
	if sr.IsTargetReserved(sharedPath) {
		t.Fatal("shared upload reservation remained after releasing all readers")
	}
	assertRegistryInvariants(t, "shared-after-u2", sr, nil)

	// Verify RebuildFromJobs maintains bidirectional invariants including conflicts and BindPartIdentity.
	now := time.Now().UTC()
	dlTarget := filepath.Join(dir, "dl.bin")
	dlPart := platform.PartFilePath(dlTarget, "dl-1")
	if err := os.WriteFile(dlPart, []byte("part"), 0o600); err != nil {
		t.Fatal(err)
	}
	partInfo, err := os.Stat(dlPart)
	if err != nil {
		t.Fatal(err)
	}

	rb := newPathRegistry()
	conflicts := rb.RebuildFromJobs([]*transfer.Job{
		{ID: "dl-1", Direction: transfer.DirectionDownload, LocalPath: dlTarget, PartPath: dlPart, State: transfer.StatePaused, CreatedAt: now},
		{ID: "dl-conflict", Direction: transfer.DirectionDownload, LocalPath: dlTarget, PartPath: platform.PartFilePath(dlTarget, "dl-conflict"), State: transfer.StateQueued, CreatedAt: now.Add(time.Second)},
		{ID: "up-1", Direction: transfer.DirectionUpload, LocalPath: sharedPath, State: transfer.StateQueued, CreatedAt: now.Add(2 * time.Second)},
		{ID: "done-1", Direction: transfer.DirectionUpload, LocalPath: sharedPath, State: transfer.StateCompleted, CreatedAt: now.Add(3 * time.Second)},
	})
	if len(conflicts) != 1 || conflicts[0].JobID != "dl-conflict" {
		t.Fatalf("RebuildFromJobs conflicts = %+v, want [dl-conflict]", conflicts)
	}
	if err := rb.BindPartIdentity("dl-1", dlPart, partInfo); err != nil {
		t.Fatalf("BindPartIdentity(dl-1) = %v", err)
	}
	assertRegistryInvariants(t, "rebuild-after-bind", rb, nil)
	rb.ReleaseTarget("dl-1")
	assertRegistryInvariants(t, "rebuild-after-release-target", rb, nil)
	rb.Release("dl-1")
	rb.Release("dl-conflict")
	rb.Release("up-1")
	assertRegistryInvariants(t, "rebuild-after-release-all", rb, nil)
}

func BenchmarkRegistryReleaseDistinctSources(b *testing.B) {
	for _, n := range []int{100, 1400, 10000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			ids := make([]transfer.JobID, n)
			keys := make([]resolvedPath, n)
			for i := 0; i < n; i++ {
				ids[i] = transfer.JobID(fmt.Sprintf("job-%d", i))
				keys[i] = resolvedPath{key: fmt.Sprintf("d:/bench/distinct/file-%05d.bin", i)}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for iter := 0; iter < b.N; iter++ {
				b.StopTimer()
				r := newPathRegistry()
				r.mu.Lock()
				for i := 0; i < n; i++ {
					r.addUploadLocked(ids[i], keys[i])
				}
				r.mu.Unlock()
				b.StartTimer()

				for i := 0; i < n; i++ {
					r.Release(ids[i])
				}
			}
		})
	}
}

func BenchmarkRegistryReleaseSharedSource(b *testing.B) {
	for _, n := range []int{100, 1400, 10000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			ids := make([]transfer.JobID, n)
			for i := 0; i < n; i++ {
				ids[i] = transfer.JobID(fmt.Sprintf("job-%d", i))
			}
			shared := resolvedPath{key: "d:/bench/shared/source.bin"}
			b.ReportAllocs()
			b.ResetTimer()
			for iter := 0; iter < b.N; iter++ {
				b.StopTimer()
				r := newPathRegistry()
				r.mu.Lock()
				for i := 0; i < n; i++ {
					r.addUploadLocked(ids[i], shared)
				}
				r.mu.Unlock()
				b.StartTimer()

				for i := 0; i < n; i++ {
					r.Release(ids[i])
				}
			}
		})
	}
}
