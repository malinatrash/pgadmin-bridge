package journal_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/journal"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
)

func TestJournal_layouts(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	records := journal.New(&out)
	logger := records.Logger()

	logger.Info(event.Statement, event.KeyTarget, "main/app", event.KeyTook, 1234*time.Millisecond,
		event.KeyTag, "SELECT 2", event.KeySQL, "select *\n  from   t")
	logger.Info(event.Call, event.KeyLane, "prod[0]", event.KeyMethod, "GET", event.KeyPath, "/sqleditor/poll/1",
		event.KeyStatus, "200", event.KeyTook, 54*time.Millisecond)
	logger.Info(event.Session, event.KeyMark, event.MarkOpened, event.KeyText, "main/app (tid 1 on prod[0])")
	logger.Info(event.Problem, event.KeyText, "pgAdmin prod: no answer")
	logger.Info("config saved from the web UI")
	logger.With("instance", "prod").Info("scan", "error", errors.New("boom"))

	expected := []string{
		"main/app   1234ms SELECT 2 | select * from t",
		"  http prod[0] GET /sqleditor/poll/1 -> 200     54ms",
		"[+] main/app (tid 1 on prod[0])",
		"[!] pgAdmin prod: no answer",
		"config saved from the web UI",
		"scan instance=prod error=boom",
	}

	lines := records.Tail(100)
	if len(lines) != len(expected) {
		t.Fatalf("the journal holds %d lines, want %d", len(lines), len(expected))
	}

	for i, line := range lines {
		if stamp, text, _ := strings.Cut(line, " "); len(stamp) != len("15:04:05") || text != expected[i] {
			t.Errorf("line %d = %q, want a time and %q", i, line, expected[i])
		}
	}

	if written := strings.Count(out.String(), "\n"); written != len(expected) {
		t.Errorf("%d lines were written out, want %d", written, len(expected))
	}
}

func TestJournal_keepsTheLatest(t *testing.T) {
	t.Parallel()

	records := journal.New(&bytes.Buffer{})
	logger := records.Logger()

	for i := range 2500 {
		logger.Info("line", "n", i)
	}

	lines := records.Tail(3)
	if len(lines) != 3 || !strings.HasSuffix(lines[2], "n=2499") || !strings.HasSuffix(lines[0], "n=2497") {
		t.Errorf("tail = %v", lines)
	}

	if all := records.Tail(5000); len(all) != 2000 || !strings.HasSuffix(all[0], "n=500") {
		t.Errorf("the journal holds %d lines starting at %q", len(all), all[0])
	}
}

func TestJournal_longStatementsAreCut(t *testing.T) {
	t.Parallel()

	records := journal.New(&bytes.Buffer{})
	records.Logger().Info(event.Statement, event.KeyTarget, "t", event.KeyTook, time.Millisecond,
		event.KeyTag, "SELECT 1", event.KeySQL, "select '"+strings.Repeat("ы", 400)+"'")

	line := records.Tail(1)[0]
	if !strings.HasSuffix(line, "… (809 chars)") || !strings.Contains(line, "ыыы…") {
		t.Errorf("a long statement is logged as %q", line[len(line)-40:])
	}
}
