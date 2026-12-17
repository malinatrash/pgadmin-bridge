package web

import (
	"encoding/json/v2"
	"fmt"
	"net/http"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/core"
)

// Mask stands for a saved password, so the real one never leaves the bridge.
const Mask = "••••••••"

type serverView struct {
	Instance string `json:"instance"`
	Server   string `json:"server"`
	IsUnique bool   `json:"unique"`
}

type connectionView struct {
	Key         string `json:"key"`
	Client      string `json:"client"`
	Target      string `json:"target"`
	Application string `json:"application"`
	HasBackend  bool   `json:"backend"`
	IsInTx      bool   `json:"in_tx"`
	IdleSeconds int    `json:"idle_s"`
	AgeSeconds  int    `json:"age_s"`
	Queries     int64  `json:"queries"`
}

type cacheView struct {
	Entries int    `json:"entries"`
	Hits    uint64 `json:"hits"`
	Misses  uint64 `json:"misses"`
}

type trafficView struct {
	Statements uint64 `json:"statements"`
	Local      uint64 `json:"local"`
	Cached     uint64 `json:"cached"`
	Skipped    uint64 `json:"skipped"`
	Remote     uint64 `json:"remote"`
}

type instanceView struct {
	Name     string `json:"name"`
	Requests uint64 `json:"requests"`
	Failures uint64 `json:"failures"`
	P50      int64  `json:"p50_ms"`
	P95      int64  `json:"p95_ms"`
	Limit    int    `json:"limit"`
}

type stateView struct {
	Servers     []serverView     `json:"servers"`
	Cache       cacheView        `json:"cache"`
	Connections []connectionView `json:"connections"`
	Config      config.File      `json:"config"`
	Version     string           `json:"version"`
	Listen      Address          `json:"listen"`
	Traffic     trafficView      `json:"traffic"`
	Instances   []instanceView   `json:"pgadmin"`
}

// instanceEdit is an instance as the form sends it: the password may be the mask, Was its name before a rename.
type instanceEdit struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	Email         string `json:"email"`
	Password      string `json:"password"`
	IsTLSVerified *bool  `json:"verify_tls"`
	Was           string `json:"was"`
}

// edit is the settings form; what it leaves out stays as it is.
type edit struct {
	Password         *string         `json:"password"`
	IsReadOnly       *bool           `json:"read_only"`
	Timeout          *int            `json:"timeout"`
	Idle             *int            `json:"idle"`
	Lanes            *int            `json:"lanes"`
	Cache            *int            `json:"cache"`
	RowCap           *int            `json:"row_cap"`
	CanSkipUnchanged *bool           `json:"skip_unchanged"`
	Instances        *[]instanceEdit `json:"instances"`
}

type killRequest struct {
	Key string `json:"key"`
}

// state is everything the UI shows, with passwords masked.
func (s *Server) state() stateView {
	s.saving.Lock()
	file := s.file
	s.saving.Unlock()

	status := s.options.Bridge.Status()
	view := stateView{
		Servers:     make([]serverView, 0, len(status.Servers)),
		Connections: make([]connectionView, 0, len(status.Connections)),
		Instances:   make([]instanceView, 0, len(status.Instances)),
		Config:      masked(file),
		Version:     s.options.Version,
		Listen:      s.options.Listen,
		Cache:       cacheView{Entries: status.Cache.Entries, Hits: status.Cache.Hits, Misses: status.Cache.Misses},
		Traffic:     trafficView(status.Traffic),
	}

	for _, server := range status.Servers {
		view.Servers = append(view.Servers, serverView{server.Instance, server.Name, server.IsUnique})
	}

	for _, c := range status.Connections {
		view.Connections = append(view.Connections, connectionOf(c))
	}

	for _, i := range status.Instances {
		view.Instances = append(view.Instances, instanceView{
			Name:     i.Name,
			Requests: i.Requests,
			Failures: i.Failures,
			P50:      i.P50.Milliseconds(),
			P95:      i.P95.Milliseconds(),
			Limit:    i.Limit,
		})
	}

	return view
}

func connectionOf(c core.Connection) connectionView {
	return connectionView{
		Key:         c.Key,
		Client:      c.Client,
		Target:      c.Target,
		Application: c.Application,
		HasBackend:  c.HasBackend,
		IsInTx:      c.IsInTx,
		IdleSeconds: int(c.Idle.Seconds()),
		AgeSeconds:  int(c.Age.Seconds()),
		Queries:     c.Queries,
	}
}

func masked(file config.File) config.File {
	shown := file
	shown.Password = maskOf(file.Password)
	shown.Instances = make([]config.Instance, 0, len(file.Instances))

	for _, instance := range file.Instances {
		instance.Password = maskOf(instance.Password)
		shown.Instances = append(shown.Instances, instance)
	}

	return shown
}

func maskOf(password string) string {
	if password == "" {
		return ""
	}

	return Mask
}

// save applies the settings form: checked, written down and put into effect without a restart.
func (s *Server) save(r *http.Request) (any, error) {
	var form edit
	if err := json.UnmarshalRead(r.Body, &form); err != nil {
		return nil, fmt.Errorf("invalid settings: %w", err)
	}

	s.saving.Lock()

	file := merged(s.file, form)

	err := file.Validate()
	if err == nil {
		err = config.Save(s.options.Storage, file)
	}

	if err == nil {
		s.file = file
	}

	s.saving.Unlock()

	if err != nil {
		return nil, err
	}

	s.options.Bridge.Apply(file.Settings())
	s.options.Logger.Info("config saved from the web UI")
	s.options.Bridge.Rescan(r.Context())

	return s.state(), nil
}

// merged lays the form over the current settings; a masked password means "unchanged".
func merged(current config.File, form edit) config.File {
	file := current
	file.Password = pick(form.Password, current.Password)
	file.IsReadOnly = pick(form.IsReadOnly, current.IsReadOnly)
	file.Timeout = pick(form.Timeout, current.Timeout)
	file.Idle = pick(form.Idle, current.Idle)
	file.Lanes = pick(form.Lanes, current.Lanes)
	file.Cache = pick(form.Cache, current.Cache)
	file.RowCap = pick(form.RowCap, current.RowCap)
	file.CanSkipUnchanged = pick(form.CanSkipUnchanged, current.CanSkipUnchanged)

	if file.Password == Mask {
		file.Password = current.Password
	}

	if form.Instances == nil {
		return file
	}

	file.Instances = make([]config.Instance, 0, len(*form.Instances))
	for _, edited := range *form.Instances {
		file.Instances = append(file.Instances, edited.resolve(current))
	}

	return file
}

// resolve turns a form entry into an instance, taking a masked password from what is saved.
func (e instanceEdit) resolve(current config.File) config.Instance {
	instance := config.Instance{
		Name:          e.Name,
		URL:           e.URL,
		Email:         e.Email,
		Password:      e.Password,
		IsTLSVerified: e.IsTLSVerified == nil || *e.IsTLSVerified,
	}

	if instance.Password != Mask {
		return instance
	}

	instance.Password = ""
	previous := e.Name

	if e.Was != "" {
		previous = e.Was
	}

	for _, saved := range current.Instances {
		if saved.Name == previous {
			instance.Password = saved.Password
		}
	}

	return instance
}

// test signs in to one instance as entered, saved or not, and lists its servers.
func (s *Server) test(r *http.Request) (any, error) {
	var form instanceEdit
	if err := json.UnmarshalRead(r.Body, &form); err != nil {
		return nil, fmt.Errorf("invalid instance: %w", err)
	}

	s.saving.Lock()
	instance := form.resolve(s.file)
	s.saving.Unlock()

	trial := config.Default()
	trial.Instances = []config.Instance{instance}

	if err := trial.Validate(); err != nil {
		return nil, err
	}

	servers, err := s.options.Bridge.Probe(r.Context(), instance.Port())
	if err != nil {
		return nil, err
	}

	return map[string][]string{"servers": servers}, nil
}

// kill disconnects one client; its backend is released by its session.
func (s *Server) kill(r *http.Request) (any, error) {
	var request killRequest
	if err := json.UnmarshalRead(r.Body, &request); err != nil {
		return nil, fmt.Errorf("invalid request: %w", err)
	}

	s.options.Bridge.Kill(request.Key)

	return s.state(), nil
}

func pick[T any](sent *T, current T) T {
	if sent != nil {
		return *sent
	}

	return current
}
