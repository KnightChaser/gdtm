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
	if r := m.active; r != nil && r.id == j.ID {
		m.stopTimerLocked(r)
		r.lastEmit = now
		if j.State == StateTransferring {
			activity = r.live.sample(now, j.ConfirmedOffset)
			if r.live.current != nil && !r.live.current.finished.Load() {
				m.scheduleLocked(r)
			}
		} else {
			r.live = activityWindow{}
		}
	}
	m.events = append(m.events, TelemetrySnapshot{
		JobID:          j.ID,
		State:          j.State,
		ConfirmedBytes: j.ConfirmedOffset,
		TotalBytes:     j.TotalBytes,
		Timestamp:      now,
		Activity:       activity,
	})
}

// One caller drains the FIFO outside mu. Reentrant or concurrent publishers
// append under the same lock, preserving the order of committed transitions.
func (m *Manager) unlockAndDeliver() {
	if m.delivering || len(m.events) == 0 {
		m.mu.Unlock()
		return
	}
	m.delivering = true
	for len(m.events) > 0 {
		s := m.events[0]
		m.events[0] = TelemetrySnapshot{}
		m.events = m.events[1:]
		m.mu.Unlock()
		m.onSnapshot(s)
		m.mu.Lock()
	}
	m.delivering = false
	m.mu.Unlock()
}

func (m *Manager) progress(r *execution, n int64) {
	m.mu.Lock()
	defer m.unlockAndDeliver()
	j := m.jobs[r.id]
	if m.active != r || j == nil || (j.State != StatePreparing && j.State != StateTransferring) {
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
		if m.active != r || r.timer != timer {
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
