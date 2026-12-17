package core

import "sync/atomic"

// Traffic counts where the answers to client statements came from.
type Traffic struct {
	Statements uint64
	Local      uint64
	Cached     uint64
	Skipped    uint64
	Remote     uint64
}

type traffic struct {
	local   atomic.Uint64
	cached  atomic.Uint64
	skipped atomic.Uint64
	remote  atomic.Uint64
}

func (t *traffic) count(via string) {
	switch via {
	case viaLocal:
		t.local.Add(1)
	case viaCached:
		t.cached.Add(1)
	case viaSkipped:
		t.skipped.Add(1)
	default:
		t.remote.Add(1)
	}
}

func (t *traffic) snapshot() Traffic {
	seen := Traffic{
		Local:   t.local.Load(),
		Cached:  t.cached.Load(),
		Skipped: t.skipped.Load(),
		Remote:  t.remote.Load(),
	}
	seen.Statements = seen.Local + seen.Cached + seen.Skipped + seen.Remote

	return seen
}
