package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/datadir"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
)

func storageWith(t *testing.T, content string) *datadir.Dir {
	t.Helper()

	storage, err := datadir.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if content != "" {
		if err := storage.Write("config.json", []byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	return storage
}

func TestLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		cache    int
		rowCap   int
		lanes    int
		verified bool
	}{
		{name: "no file", cache: 3600, rowCap: 100_000, lanes: 4},
		{name: "broken file", content: "{not json", cache: 3600, rowCap: 100_000, lanes: 4},
		{
			name:     "file of version one gets the checked cache",
			content:  `{"password":"p","cache":0,"lanes":2,"instances":[{"name":"a","url":"http://a"}]}`,
			cache:    3600,
			rowCap:   100_000,
			lanes:    2,
			verified: true,
		},
		{
			name:     "file of version one keeps a cache the user chose",
			content:  `{"cache":30,"instances":[{"name":"a","url":"http://a","verify_tls":false}]}`,
			cache:    30,
			rowCap:   100_000,
			lanes:    4,
			verified: false,
		},
		{
			name:    "file of version two keeps the cache off",
			content: `{"version":2,"cache":0,"row_cap":0}`,
			cache:   0,
			rowCap:  0,
			lanes:   4,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			file := config.Load(storageWith(t, tt.content))
			if file.Cache != tt.cache || file.RowCap != tt.rowCap || file.Lanes != tt.lanes || file.Version != 2 {
				t.Errorf("loaded %+v", file)
			}

			if len(file.Instances) == 1 && file.Instances[0].IsTLSVerified != tt.verified {
				t.Errorf("certificate check = %v, want %v", file.Instances[0].IsTLSVerified, tt.verified)
			}

			if file.Instances == nil {
				t.Error("instances are nil, which the web UI would read as null")
			}
		})
	}
}

func TestSaveAndLoad(t *testing.T) {
	t.Parallel()

	storage := storageWith(t, "")
	file := config.Default()
	file.Password, file.IsReadOnly, file.CanSkipUnchanged = "p", true, true
	file.Instances = []config.Instance{{Name: "prod", URL: "https://pgadmin", Email: "e", Password: "s"}}

	if err := config.Save(storage, file); err != nil {
		t.Fatal(err)
	}

	loaded := config.Load(storage)
	if loaded.Password != "p" || !loaded.IsReadOnly || !loaded.CanSkipUnchanged || loaded.Instances[0] != file.Instances[0] {
		t.Errorf("loaded %+v, saved %+v", loaded, file)
	}
}

func TestFile_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		change   func(*config.File)
		expected string
	}{
		{name: "defaults", change: func(*config.File) {}},
		{
			name: "two instances with one name",
			change: func(f *config.File) {
				f.Instances = []config.Instance{{Name: "a", URL: "http://a"}, {Name: "a", URL: "http://b"}}
			},
			expected: "unique name",
		},
		{
			name:     "unnamed instance",
			change:   func(f *config.File) { f.Instances = []config.Instance{{URL: "http://a"}} },
			expected: "unique name",
		},
		{
			name:     "slash in a name",
			change:   func(f *config.File) { f.Instances = []config.Instance{{Name: "a/b", URL: "http://a"}} },
			expected: "cannot contain '/'",
		},
		{
			name:     "url without a scheme",
			change:   func(f *config.File) { f.Instances = []config.Instance{{Name: "a", URL: "pgadmin"}} },
			expected: "http:// or https://",
		},
		{name: "negative row cap", change: func(f *config.File) { f.RowCap = -1 }, expected: "row_cap must be"},
		{name: "no lanes", change: func(f *config.File) { f.Lanes = 0 }, expected: "between 1 and 16"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			file := config.Default()
			tt.change(&file)

			err := file.Validate()
			if tt.expected == "" && err != nil {
				t.Errorf("Validate = %v, want no error", err)
			}

			if tt.expected != "" && (err == nil || !strings.Contains(err.Error(), tt.expected)) {
				t.Errorf("Validate = %v, want an error about %q", err, tt.expected)
			}
		})
	}
}

func TestFile_Settings(t *testing.T) {
	t.Parallel()

	file := config.Default()
	file.Timeout, file.Idle, file.Cache = 30, 600, 60
	file.Instances = []config.Instance{{Name: "prod", URL: "https://pgadmin", IsTLSVerified: true}}

	settings := file.Settings()
	if settings.Timeout != 30*time.Second || settings.Idle != 10*time.Minute || settings.Cache != time.Minute {
		t.Errorf("durations = %v, %v, %v", settings.Timeout, settings.Idle, settings.Cache)
	}

	if len(settings.Instances) != 1 || !settings.Instances[0].IsTLSVerified || settings.Instances[0].Name != "prod" {
		t.Errorf("instances = %+v", settings.Instances)
	}
}
