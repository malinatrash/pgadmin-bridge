package pgadmin

import (
	"testing"
	"time"
)

func TestNextDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		delay    time.Duration
		expected time.Duration
		elapsed  time.Duration
		want     time.Duration
	}{
		{name: "first poll after a quick start", elapsed: 5 * time.Millisecond, want: 5 * time.Millisecond},
		{name: "doubles", delay: 40 * time.Millisecond, elapsed: time.Second, want: 80 * time.Millisecond},
		{name: "starts from what the tool usually takes", expected: 800 * time.Millisecond, elapsed: time.Second, want: 200 * time.Millisecond},
		{name: "half a second at most while young", delay: 400 * time.Millisecond, elapsed: 3 * time.Second, want: 500 * time.Millisecond},
		{name: "a second after ten", delay: 500 * time.Millisecond, elapsed: 20 * time.Second, want: time.Second},
		{name: "two seconds after a minute", delay: time.Second, elapsed: 2 * time.Minute, want: 2 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := nextDelay(tt.delay, tt.expected, tt.elapsed); got != tt.want {
				t.Errorf("nextDelay(%v, %v, %v) = %v, want %v", tt.delay, tt.expected, tt.elapsed, got, tt.want)
			}
		})
	}
}
