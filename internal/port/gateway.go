package port

import (
	"context"
	"time"
)

// Instance is one pgAdmin the bridge signs in to.
type Instance struct {
	Name          string
	URL           string
	Email         string
	Password      string
	IsTLSVerified bool
}

// Server is one server found in a pgAdmin tree.
type Server struct {
	Instance string
	Name     string
	IsUnique bool
}

// InstanceStats is the recent load the bridge put on one pgAdmin.
type InstanceStats struct {
	Name     string
	Requests uint64
	Failures uint64
	P50      time.Duration
	P95      time.Duration
	Limit    int
}

// Opener opens a backend for a client target.
type Opener interface {
	Open(ctx context.Context, target Target) (Backend, error)
}

// Directory lists the servers clients can name.
type Directory interface {
	Servers() []Server
	Rescan(ctx context.Context) []Server
}

// Prober signs in to an instance that is not saved yet.
type Prober interface {
	Probe(ctx context.Context, instance Instance) ([]string, error)
}

// Configurer applies a new set of instances.
type Configurer interface {
	Configure(instances []Instance, lanes int)
}

// Meter reports the load per instance.
type Meter interface {
	Stats() []InstanceStats
}

// Gateway is everything the core asks of pgAdmin.
type Gateway interface {
	Opener
	Directory
	Prober
	Configurer
	Meter
}

// Storage keeps small named documents between runs.
type Storage interface {
	Read(name string) ([]byte, error)
	Write(name string, data []byte) error
}
