package transfer

import "time"

// A state transition supersedes any delayed progress for this execution.
// Callers hold mu until the immutable snapshot has been queued.
func (m *Manager) snapshotLocked(j *Job) {
	if m.onSnapshot == nil {
		return
	}
	now := m.now()
	var activity Activity
	if r := m.active[j.ID]; r != nil {
		m.stopTimerLocked(r)
		r.lastEmit = now
		if j.State == StateTransferring {
			r.hash = hashWindow{}
			activity = r.live.sample(now, j.ConfirmedOffset)
			if r.live.current != nil && !r.live.current.finished.Load() {
				m.scheduleLocked(r)
			}
		} else if j.State == StatePreparing || j.State == StateVerifying {
			r.live = activityWindow{}
			activity.Hash = r.hash.sample(now)
			if r.hash.current != nil && !r.hash.current.finished.Load() {
				m.scheduleLocked(r)
			}
		} else {
			r.live = activityWindow{}
			r.hash = hashWindow{}
		}
	}
	snap := TelemetrySnapshot{
		JobID:          j.ID,
		State:          j.State,
		ConfirmedBytes: j.ConfirmedOffset,
		TotalBytes:     j.TotalBytes,
		Timestamp:      now,
		Activity:       activity,
	}
	m.deliveries = append(m.deliveries, deliveryItem{snap: &snap})
}

// A single FIFO publisher runs independently of the worker. A callback
// can therefore pause, cancel or remove a job and wait for its runner.
func (m *Manager) unlockAndDeliver() {
	if !m.delivering && len(m.deliveries) != 0 {
		m.delivering = true
		m.publishers.Add(1)
		go m.drainEvents()
	}
	m.mu.Unlock()
}

func (m *Manager) drainEvents() {
	defer m.publishers.Done()
	m.mu.Lock()
	for len(m.deliveries) > 0 {
		next := m.deliveries[0]
		m.deliveries[0] = deliveryItem{}
		m.deliveries = m.deliveries[1:]
		snapFn := m.onSnapshot
		drainFn := m.onQueueDrain
		m.mu.Unlock()
		if next.snap != nil && snapFn != nil {
			snapFn(*next.snap)
		} else if next.drain != nil && drainFn != nil {
			drainFn(*next.drain)
		}
		m.mu.Lock()
	}
	m.delivering = false
	m.mu.Unlock()
}

func (m *Manager) progress(r *execution, n int64) {
	m.mu.Lock()
	defer m.unlockAndDeliver()
	j := m.jobs[r.id]
	if !m.isCurrentActiveLocked(r) || j == nil || (j.State != StatePreparing && j.State != StateTransferring) {
		return
	}
	// Probe reconciliation can move backward during Preparing. The next
	// transition must carry this new value even if no payload has run yet.
	j.ConfirmedOffset = n
	r.live.commit(n)
	if m.onSnapshot == nil {
		return
	}
	remaining := m.emitInterval - m.now().Sub(r.lastEmit)
	if remaining <= 0 {
		m.snapshotLocked(j)
		return
	}
	m.scheduleLocked(r)
}

func (m *Manager) scheduleLocked(r *execution) {
	if m.onSnapshot == nil || r.timer != nil {
		return
	}
	remaining := max(0, m.emitInterval-m.now().Sub(r.lastEmit))
	// Only one timer per active job. Read the latest committed value at expiry.
	m.timers.Add(1)
	var timer *time.Timer
	timer = time.AfterFunc(remaining, func() {
		defer m.timers.Done()
		m.mu.Lock()
		defer m.unlockAndDeliver()
		if !m.isCurrentActiveLocked(r) || r.timer != timer {
			return
		}
		r.timer = nil
		m.snapshotLocked(m.jobs[r.id])
	})
	r.timer = timer
}

func (m *Manager) stopTimerLocked(r *execution) {
	if r.timer != nil {
		if r.timer.Stop() {
			m.timers.Done()
		}
		r.timer = nil
	}
}
