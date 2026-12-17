// Package config reads, checks and saves the settings file of the bridge.
package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	fileName       = "config.json"
	currentVersion = 2
	defaultIdle    = 600
	defaultLanes   = 4
	defaultCache   = 3600
	defaultRowCap  = 100_000
	maxLanes       = 16
)

// Instance is one pgAdmin as it is stored and as the web UI sends it.
type Instance struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	Email         string `json:"email"`
	Password      string `json:"password"`
	IsTLSVerified bool   `json:"verify_tls"`
}

// UnmarshalJSON reads an instance; certificates are checked unless the file says otherwise.
func (i *Instance) UnmarshalJSON(data []byte) error {
	type plain Instance

	read := plain{IsTLSVerified: true}
	if err := json.Unmarshal(data, &read); err != nil {
		return err
	}

	*i = Instance(read)

	return nil
}

// File is config.json; the web UI reads and writes the same shape.
type File struct {
	Version          int        `json:"version"`
	Password         string     `json:"password"`
	IsReadOnly       bool       `json:"read_only"`
	Timeout          int        `json:"timeout"`
	Idle             int        `json:"idle"`
	Lanes            int        `json:"lanes"`
	Cache            int        `json:"cache"`
	RowCap           int        `json:"row_cap"`
	CanSkipUnchanged bool       `json:"skip_unchanged"`
	Instances        []Instance `json:"instances"`
}

// Default returns the settings of a fresh install.
func Default() File {
	return File{
		Version:   currentVersion,
		Idle:      defaultIdle,
		Lanes:     defaultLanes,
		Cache:     defaultCache,
		RowCap:    defaultRowCap,
		Instances: []Instance{},
	}
}

// Load reads the settings; a missing or unreadable file means a fresh install.
func Load(storage port.Storage) File {
	file := Default()
	file.Version = 0

	data, err := storage.Read(fileName)
	if err != nil || json.Unmarshal(data, &file) != nil {
		return Default()
	}

	if file.Instances == nil {
		file.Instances = []Instance{}
	}

	return upgraded(file)
}

// upgraded turns the catalog cache on for files written before it could prove its answers.
func upgraded(file File) File {
	if file.Version < currentVersion && file.Cache == 0 {
		file.Cache = defaultCache
	}

	file.Version = currentVersion

	return file
}

// Save writes the settings down.
func Save(storage port.Storage, file File) error {
	data, err := json.Marshal(file, jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("encoding the settings: %w", err)
	}

	if err := storage.Write(fileName, data); err != nil {
		return fmt.Errorf("saving the settings: %w", err)
	}

	return nil
}

// Validate reports the first thing wrong with what the web UI sent.
func (f File) Validate() error {
	names := map[string]bool{}

	for _, instance := range f.Instances {
		if instance.Name == "" || names[instance.Name] {
			return errors.New("every pgAdmin instance needs a unique name")
		}

		names[instance.Name] = true
	}

	for _, instance := range f.Instances {
		if strings.Contains(instance.Name, "/") {
			return errors.New("instance names cannot contain '/'")
		}
	}

	for _, instance := range f.Instances {
		if !strings.HasPrefix(instance.URL, "http://") && !strings.HasPrefix(instance.URL, "https://") {
			return errors.New("instance url must start with http:// or https://")
		}
	}

	return f.validateNumbers()
}

func (f File) validateNumbers() error {
	numbers := []struct {
		name  string
		value int
	}{
		{"timeout", f.Timeout}, {"idle", f.Idle}, {"lanes", f.Lanes}, {"cache", f.Cache}, {"row_cap", f.RowCap},
	}

	for _, number := range numbers {
		if number.value < 0 {
			return fmt.Errorf("%s must be a non-negative integer", number.name)
		}
	}

	if f.Lanes < 1 || f.Lanes > maxLanes {
		return fmt.Errorf("lanes must be between 1 and %d", maxLanes)
	}

	return nil
}

// Settings converts the file into what the bridge runs on.
func (f File) Settings() core.Settings {
	instances := make([]port.Instance, 0, len(f.Instances))
	for _, instance := range f.Instances {
		instances = append(instances, instance.Port())
	}

	return core.Settings{
		Password:         f.Password,
		IsReadOnly:       f.IsReadOnly,
		Timeout:          time.Duration(f.Timeout) * time.Second,
		Idle:             time.Duration(f.Idle) * time.Second,
		Lanes:            f.Lanes,
		Cache:            time.Duration(f.Cache) * time.Second,
		RowCap:           f.RowCap,
		CanSkipUnchanged: f.CanSkipUnchanged,
		Instances:        instances,
	}
}

// Port converts the instance into what the gateway signs in with.
func (i Instance) Port() port.Instance {
	return port.Instance{
		Name:          i.Name,
		URL:           i.URL,
		Email:         i.Email,
		Password:      i.Password,
		IsTLSVerified: i.IsTLSVerified,
	}
}
