package pgadmin

import (
	"slices"
	"sync"
	"time"
)

const (
	meterWindow = 256
	growAfter   = 50
)

// meter remembers how pgAdmin answered lately.
type meter struct {
	mu       sync.Mutex
	recent   []time.Duration
	next     int
	requests uint64
	failures uint64
	streak   int
}

func newMeter() *meter {
	return &meter{recent: make([]time.Duration, 0, meterWindow)}
}

// record notes one call and returns how many calls in a row went well.
func (m *meter) record(took time.Duration, isFailure bool) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.requests++

	if isFailure {
		m.failures++
		m.streak = 0

		return 0
	}

	if len(m.recent) < meterWindow {
		m.recent = append(m.recent, took)
	} else {
		m.recent[m.next] = took
		m.next = (m.next + 1) % meterWindow
	}

	m.streak++

	return m.streak
}

func (m *meter) summary() (requests, failures uint64, p50, p95 time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.recent) == 0 {
		return m.requests, m.failures, 0, 0
	}

	sorted := slices.Clone(m.recent)
	slices.Sort(sorted)

	return m.requests, m.failures, sorted[len(sorted)/2], sorted[len(sorted)*95/100]
}
