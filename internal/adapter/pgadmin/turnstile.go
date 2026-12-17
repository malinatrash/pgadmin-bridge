package pgadmin

import (
	"context"
	"fmt"
	"sync"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

// turnstile lets a limited number of callers through at a time, interactive ones first.
type turnstile struct {
	mu       sync.Mutex
	capacity int
	reserve  int
	inside   int
	urgent   []chan struct{}
	patient  []chan struct{}
}

func newTurnstile(capacity, reserve int) *turnstile {
	return &turnstile{capacity: capacity, reserve: reserve, urgent: []chan struct{}{}, patient: []chan struct{}{}}
}

// enter waits for a free slot; background callers leave the reserve to interactive ones.
func (t *turnstile) enter(ctx context.Context, priority port.Priority) error {
	t.mu.Lock()

	isBackground := priority == port.PriorityBackground
	if t.admits(isBackground) && !t.hasWaiting(isBackground) {
		t.inside++
		t.mu.Unlock()

		return nil
	}

	turn := make(chan struct{})
	if isBackground {
		t.patient = append(t.patient, turn)
	} else {
		t.urgent = append(t.urgent, turn)
	}

	t.mu.Unlock()

	select {
	case <-turn:
		return nil
	case <-ctx.Done():
		t.abandon(turn)

		return fmt.Errorf("waiting for a free pgAdmin session: %w", ctx.Err())
	}
}

// leave frees a slot and lets the next caller in.
func (t *turnstile) leave() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.inside--
	t.admit()
}

// resize changes how many callers may be inside at once.
func (t *turnstile) resize(capacity int) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.capacity = capacity
	t.admit()
}

func (t *turnstile) size() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.capacity
}

func (t *turnstile) admits(isBackground bool) bool {
	limit := t.capacity
	if isBackground {
		limit = max(1, t.capacity-t.reserve)
	}

	return t.inside < limit
}

func (t *turnstile) hasWaiting(isBackground bool) bool {
	return len(t.urgent) > 0 || (isBackground && len(t.patient) > 0)
}

func (t *turnstile) admit() {
	for len(t.urgent) > 0 && t.admits(false) {
		t.inside++
		close(t.urgent[0])
		t.urgent = t.urgent[1:]
	}

	for len(t.patient) > 0 && t.admits(true) {
		t.inside++
		close(t.patient[0])
		t.patient = t.patient[1:]
	}
}

// abandon gives up a place in the queue, or the slot if it was granted meanwhile.
func (t *turnstile) abandon(turn chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()

	select {
	case <-turn:
		t.inside--
		t.admit()

		return
	default:
	}

	t.urgent = without(t.urgent, turn)
	t.patient = without(t.patient, turn)
}

func without(queue []chan struct{}, turn chan struct{}) []chan struct{} {
	kept := make([]chan struct{}, 0, len(queue))

	for _, waiting := range queue {
		if waiting != turn {
			kept = append(kept, waiting)
		}
	}

	return kept
}
