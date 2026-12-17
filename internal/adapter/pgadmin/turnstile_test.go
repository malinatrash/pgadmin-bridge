package pgadmin

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

// queued starts a caller and waits until it stands in the queue.
func queued(t *testing.T, gate *turnstile, priority port.Priority, order *[]string, mu *sync.Mutex, name string) {
	t.Helper()

	before := gate.queueLength()

	go func() {
		if err := gate.enter(context.Background(), priority); err != nil {
			return
		}

		mu.Lock()

		*order = append(*order, name)
		mu.Unlock()
		gate.leave()
	}()

	for gate.queueLength() == before {
		time.Sleep(time.Millisecond)
	}
}

func (t *turnstile) queueLength() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	return len(t.urgent) + len(t.patient)
}

func TestTurnstile_interactiveCallersGoFirst(t *testing.T) {
	t.Parallel()

	gate := newTurnstile(1, 0)
	if err := gate.enter(t.Context(), port.PriorityInteractive); err != nil {
		t.Fatal(err)
	}

	var (
		mu    sync.Mutex
		order []string
	)

	queued(t, gate, port.PriorityBackground, &order, &mu, "introspection 1")
	queued(t, gate, port.PriorityBackground, &order, &mu, "introspection 2")
	queued(t, gate, port.PriorityInteractive, &order, &mu, "user query")
	gate.leave()

	for {
		mu.Lock()
		done := len(order) == 3
		mu.Unlock()

		if done {
			break
		}

		time.Sleep(time.Millisecond)
	}

	if order[0] != "user query" || order[1] != "introspection 1" {
		t.Errorf("callers went through as %v", order)
	}
}

func TestTurnstile_keepsASlotForInteractiveCallers(t *testing.T) {
	t.Parallel()

	gate := newTurnstile(2, 1)
	if err := gate.enter(t.Context(), port.PriorityBackground); err != nil {
		t.Fatal(err)
	}

	waiting, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	if err := gate.enter(waiting, port.PriorityBackground); err == nil {
		t.Fatal("a second background caller took the slot kept for interactive ones")
	}

	if err := gate.enter(t.Context(), port.PriorityInteractive); err != nil {
		t.Fatalf("an interactive caller could not take the kept slot: %v", err)
	}

	if gate.queueLength() != 0 {
		t.Error("a caller that gave up is still in the queue")
	}
}

func TestTurnstile_resize(t *testing.T) {
	t.Parallel()

	gate := newTurnstile(1, 0)
	if err := gate.enter(t.Context(), port.PriorityInteractive); err != nil {
		t.Fatal(err)
	}

	entered := make(chan error, 1)

	go func() { entered <- gate.enter(context.Background(), port.PriorityInteractive) }()

	for gate.queueLength() == 0 {
		time.Sleep(time.Millisecond)
	}

	gate.resize(2)

	if err := <-entered; err != nil {
		t.Fatalf("a caller did not get the slot a wider gate has: %v", err)
	}

	if gate.size() != 2 {
		t.Errorf("size = %d, want 2", gate.size())
	}
}
