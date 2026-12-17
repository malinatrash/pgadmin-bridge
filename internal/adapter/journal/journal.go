// Package journal lays log records out as one line each and keeps the latest for the web UI.
package journal

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
)

const (
	capacity = 2000
	sqlLimit = 500
)

// Journal is the bridge's log: a writer plus a ring of the latest lines.
type Journal struct {
	mu    sync.Mutex
	out   io.Writer
	lines []string
	next  int
}

// New returns a journal that also writes every line to out.
func New(out io.Writer) *Journal {
	return &Journal{out: out, lines: make([]string, 0, capacity)}
}

// Logger returns a logger that writes into the journal.
func (j *Journal) Logger() *slog.Logger {
	return slog.New(&handler{journal: j, attrs: []slog.Attr{}})
}

// Tail returns up to n latest lines, oldest first.
func (j *Journal) Tail(n int) []string {
	j.mu.Lock()
	defer j.mu.Unlock()

	ordered := make([]string, 0, len(j.lines))
	if len(j.lines) == capacity {
		ordered = append(ordered, j.lines[j.next:]...)
		ordered = append(ordered, j.lines[:j.next]...)
	} else {
		ordered = append(ordered, j.lines...)
	}

	if len(ordered) > n {
		ordered = ordered[len(ordered)-n:]
	}

	return ordered
}

func (j *Journal) add(line string) error {
	j.mu.Lock()
	defer j.mu.Unlock()

	if len(j.lines) < capacity {
		j.lines = append(j.lines, line)
	} else {
		j.lines[j.next] = line
		j.next = (j.next + 1) % capacity
	}

	if _, err := fmt.Fprintln(j.out, line); err != nil {
		return fmt.Errorf("writing log line: %w", err)
	}

	return nil
}

type handler struct {
	journal *Journal
	attrs   []slog.Attr
}

func (h *handler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h *handler) Handle(_ context.Context, record slog.Record) error {
	fields := make(map[string]slog.Value, len(h.attrs)+record.NumAttrs())
	order := make([]string, 0, len(h.attrs)+record.NumAttrs())
	collect := func(a slog.Attr) bool {
		if _, seen := fields[a.Key]; !seen {
			order = append(order, a.Key)
		}

		fields[a.Key] = a.Value.Resolve()

		return true
	}

	for _, a := range h.attrs {
		collect(a)
	}

	record.Attrs(collect)

	stamp := record.Time.Format(time.TimeOnly)

	return h.journal.add(stamp + " " + layout(record.Message, fields, order))
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)

	return &handler{journal: h.journal, attrs: merged}
}

func (h *handler) WithGroup(string) slog.Handler {
	return h
}

func layout(message string, fields map[string]slog.Value, order []string) string {
	text := func(key string) string { return fields[key].String() }
	took := func() string { return fmt.Sprintf("%6dms", fields[event.KeyTook].Duration().Milliseconds()) }

	switch message {
	case event.Statement:
		return fmt.Sprintf("%s %s %s | %s", text(event.KeyTarget), took(), text(event.KeyTag), oneLine(text(event.KeySQL)))
	case event.Call:
		call := text(event.KeyMethod) + " " + text(event.KeyPath)
		return fmt.Sprintf("  http %s %s -> %s %s", text(event.KeyLane), call, text(event.KeyStatus), took())
	case event.Session:
		return fmt.Sprintf("[%s] %s", text(event.KeyMark), text(event.KeyText))
	case event.Problem:
		return "[!] " + text(event.KeyText)
	default:
		return plain(message, fields, order)
	}
}

func plain(message string, fields map[string]slog.Value, order []string) string {
	var line strings.Builder

	line.WriteString(message)

	for _, key := range order {
		line.WriteString(" " + key + "=" + fields[key].String())
	}

	return line.String()
}

func oneLine(sql string) string {
	flat := strings.Join(strings.Fields(sql), " ")
	if len(flat) <= sqlLimit {
		return flat
	}

	cut := sqlLimit
	for cut > 0 && !isRuneStart(flat[cut]) {
		cut--
	}

	return fmt.Sprintf("%s… (%d chars)", flat[:cut], len(flat))
}

func isRuneStart(b byte) bool {
	return b&0xC0 != 0x80
}
