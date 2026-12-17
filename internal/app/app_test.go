package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/datadir"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgadmin/pgadmintest"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/adapter/pgwire/pgwiretest"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/app"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/config"
)

const (
	instanceName  = "test"
	proxyPassword = "pw"
	lanes         = 2
	settleTimeout = 5 * time.Second
)

// stand is a running bridge wired to a fake pgAdmin.
type stand struct {
	t        *testing.T
	fake     *pgadmintest.Fake
	log      *journalBuffer
	dir      string
	stop     func()
	postgres string
	web      string
}

type journalBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *journalBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.data.Write(p)
}

func (b *journalBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.data.String()
}

// start runs a bridge with the settings the tests share; tweak changes them before the first read.
func start(t *testing.T, tweak func(*config.File)) *stand {
	t.Helper()

	fake := pgadmintest.New(t,
		pgadmintest.Server{ID: 7, Label: "main", Database: "postgres", IsConnected: true},
		pgadmintest.Server{ID: 8, Label: "other", Database: "postgres"},
	)

	return startOn(t, fake, t.TempDir(), tweak)
}

// startOn runs a bridge against a fake that is already up, keeping its files in dir.
func startOn(t *testing.T, fake *pgadmintest.Fake, dir string, tweak func(*config.File)) *stand {
	t.Helper()

	file := config.Default()
	file.Password, file.Timeout, file.Lanes, file.Cache, file.RowCap = proxyPassword, 300, lanes, 0, 0
	file.Instances = []config.Instance{{
		Name:          instanceName,
		URL:           fake.URL(),
		Email:         pgadmintest.Email,
		Password:      pgadmintest.Password,
		IsTLSVerified: true,
	}}

	if tweak != nil {
		tweak(&file)
	}

	storage, err := datadir.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := config.Save(storage, file); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	log := &journalBuffer{}

	bridge, err := app.New(ctx, app.Options{Host: "127.0.0.1", DataDir: dir, Out: log})
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	stopped := make(chan error, 1)

	go func() { stopped <- bridge.Run(ctx) }()

	stop := sync.OnceFunc(func() {
		cancel()

		if err := <-stopped; err != nil {
			t.Errorf("the bridge stopped with %v", err)
		}
	})
	t.Cleanup(stop)

	s := &stand{
		t:        t,
		fake:     fake,
		log:      log,
		dir:      dir,
		stop:     stop,
		postgres: bridge.PostgresAddr().String(),
		web:      bridge.WebAddr().String(),
	}
	s.eventually("the server tree is scanned", func() bool { return strings.Contains(log.String(), "User = pgAdmin server") })

	return s
}

func (s *stand) connect() *pgwiretest.Client {
	s.t.Helper()

	return s.connectTo("main", "app")
}

func (s *stand) connectTo(user, database string) *pgwiretest.Client {
	s.t.Helper()

	client, refusal := pgwiretest.Connect(s.t, s.postgres, user, database, proxyPassword)
	if refusal != nil {
		s.t.Fatalf("connecting as %s to %s: %v", user, database, refusal)
	}

	return client
}

// eventually waits for something the bridge does on its own time.
func (s *stand) eventually(what string, isTrue func() bool) {
	s.t.Helper()

	deadline := time.Now().Add(settleTimeout)
	for !isTrue() {
		if time.Now().After(deadline) {
			s.t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// api calls the web UI; a nil body is a GET.
func (s *stand) api(path string, body any) map[string]any {
	s.t.Helper()

	status, raw := s.http(path, body)

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		s.t.Fatalf("%s answered %d with %q: %v", path, status, raw, err)
	}

	return decoded
}

func (s *stand) http(path string, body any) (int, []byte) {
	s.t.Helper()

	method, payload := http.MethodGet, io.Reader(nil)

	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}

		method, payload = http.MethodPost, bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(s.t.Context(), method, "http://"+s.web+path, payload)
	if err != nil {
		s.t.Fatal(err)
	}

	request.URL.Opaque = "//" + s.web + path

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		s.t.Fatal(err)
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		s.t.Fatal(err)
	}

	return response.StatusCode, raw
}

// started counts the statements sent to pgAdmin that contain a fragment.
func (s *stand) started(fragment string) int {
	count := 0

	for _, sql := range s.fake.Statements() {
		if strings.Contains(sql, fragment) {
			count++
		}
	}

	return count
}

func texts(rows [][]*string) [][]string {
	out := make([][]string, 0, len(rows))

	for _, row := range rows {
		cells := make([]string, 0, len(row))

		for _, cell := range row {
			if cell == nil {
				cells = append(cells, "<null>")

				continue
			}

			cells = append(cells, *cell)
		}

		out = append(out, cells)
	}

	return out
}

// expect compares two values by how they print, so a test can put a number next to what the wire carried.
func expect(t *testing.T, what string, got, want any) {
	t.Helper()

	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestApp_LoginAndParameters(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()

	expect(t, "server_version", client.Params["server_version"], "16.4")
	expect(t, "client_encoding", client.Params["client_encoding"], "UTF8")

	if s.fake.Logins() > lanes {
		t.Errorf("signed in %d times, want at most one per lane (%d)", s.fake.Logins(), lanes)
	}
}

func TestApp_RowsTypesAndErrors(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()

	two := client.Query("select two")
	expect(t, "kinds of a select", two.Kinds, "TDDCZ")
	expect(t, "tx after a select", two.Tx, "I")
	expect(t, "rows of a select", texts(two.Rows), [][]string{{"1", "t", "<null>"}, {"2", "f", "x"}})
	expect(t, "rows of an empty select", len(client.Query("select empty").Rows), 0)
	expect(t, "kinds of an update", client.Query("update t set x = 1").Kinds, "CZ")
	expect(t, "kinds of a block with a notice", client.Query("do $$ begin end $$").Kinds, "NCZ")
	expect(t, "rows of a long select", len(client.Query("select many").Rows), pgadmintest.Many)

	missing := client.Query("select * from nope")
	expect(t, "kinds of a failed select", missing.Kinds, "EZ")
	expect(t, "sqlstate", missing.Failure["C"], "42P01")
	expect(t, "error position", missing.Failure["P"], "15")
	expect(t, "kinds of an empty query", client.Query("").Kinds, "IZ")
}

func TestApp_TransactionStatus(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()

	expect(t, "tx after begin", client.Query("begin").Tx, "T")
	expect(t, "tx after an error", client.Query("select * from nope").Tx, "E")
	expect(t, "tx after rollback", client.Query("rollback").Tx, "I")
}

func TestApp_UnsupportedMessageIsRejected(t *testing.T) {
	t.Parallel()

	client := start(t, nil).connect()

	call := client.Roundtrip(pgwiretest.Pack('F', make([]byte, 10)), pgwiretest.Sync())
	expect(t, "kinds after a function call", call.Kinds, "EZ")
	expect(t, "sqlstate", call.Failure["C"], "08P01")
	expect(t, "kinds of the next select", client.Query("select two").Kinds, "TDDCZ")
}

func TestApp_RefusedLogins(t *testing.T) {
	t.Parallel()

	s := start(t, nil)

	_, refusal := pgwiretest.Connect(t, s.postgres, "main", "app", "nope")
	expect(t, "sqlstate of a wrong password", refusal["C"], "28P01")

	_, refusal = pgwiretest.Connect(t, s.postgres, "missing", "app", proxyPassword)
	if !strings.Contains(refusal["M"], instanceName+"/main") {
		t.Errorf("an unknown server is refused with %q, want the list of servers", refusal["M"])
	}

	_, refusal = pgwiretest.Connect(t, s.postgres, "main", "missing", proxyPassword)
	if !strings.Contains(refusal["M"], `"missing" does not exist`) {
		t.Errorf("an unknown database is refused with %q", refusal["M"])
	}
}

func TestApp_InstancePrefixAndDatabaseByID(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	s.connectTo("Test/other", "")
	s.connect()

	connected, opened := false, ""

	for _, call := range s.fake.Calls() {
		connected = connected || call.Path == "/browser/server/connect/1/8"

		if strings.Contains(call.Path, "/initialize/") {
			opened = call.Path
		}
	}

	if !connected {
		t.Error("the second server was never connected in pgAdmin")
	}

	if !strings.HasSuffix(opened, "/1/7/101") {
		t.Errorf("the database was opened with %s, want its id in the path", opened)
	}
}

func TestApp_NoPasswordNoLogin(t *testing.T) {
	t.Parallel()

	s := start(t, func(file *config.File) { file.Password = "" })

	_, refusal := pgwiretest.Connect(t, s.postgres, "main", "app", "")
	expect(t, "sqlstate without a proxy password", refusal["C"], "28000")
}

func TestApp_LostBackendReplaysSets(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	client.Query("SET search_path TO app")
	client.Query("SET TimeZone = 'UTC'")
	client.Query("SET TimeZone = 'Asia/Almaty'")
	s.fake.ExpireLogins()

	expect(t, "kinds after pgAdmin lost the backend", client.Query("select two").Kinds, "TDDCZ")

	replay := "SET statement_timeout = '300s';\nSET idle_in_transaction_session_timeout = '600s';\n" +
		"SET search_path TO app;\nSET TimeZone = 'Asia/Almaty';\nselect current_database()"
	expect(t, "probes that replay the session", s.started(replay), 1)
}

func TestApp_LocalAnswersDoNotReachPgadmin(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	before := len(s.fake.Calls())

	expect(t, "select 1", texts(client.Query("select 1").Rows), [][]string{{"1"}})
	expect(t, "kinds of a ping", client.Query("SELECT 1;").Kinds, "TDCZ")
	expect(t, "version", texts(client.Query("select version()").Rows), [][]string{{"PostgreSQL 16.4 (fake)"}})
	expect(t, "server_version", texts(client.Query("show server_version").Rows), [][]string{{"16.4"}})
	expect(t, "client_encoding", texts(client.Query("SHOW client_encoding").Rows), [][]string{{"UTF8"}})
	expect(t, "kinds of a cosmetic set", client.Query("SET application_name = 'dg'").Kinds, "CZ")
	expect(t, "kinds of another", client.Query("set extra_float_digits to 3").Kinds, "CZ")
	expect(t, "keep alive", texts(client.Query("SELECT 'keep alive'").Rows), [][]string{{"keep alive"}})

	isolation := client.Query("SHOW TRANSACTION ISOLATION LEVEL")
	expect(t, "isolation level", texts(isolation.Rows), [][]string{{"read committed"}})

	place := client.Query("select current_database() as a, current_schemas(false) as b")
	expect(t, "database and schemas", texts(place.Rows), [][]string{{"app", "{public}"}})

	expect(t, "search path", texts(client.Query("show search_path").Rows), [][]string{{`"$user", public`}})

	identity := client.Query("select current_database(), current_schema(), current_user")
	expect(t, "database, schema and user", texts(identity.Rows), [][]string{{"app", "public", "fake"}})
	expect(t, "calls to pgAdmin for what the bridge knows", len(s.fake.Calls())-before, 0)

	connections, _ := s.api("/api/state", nil)["connections"].([]any)
	if len(connections) != 1 {
		t.Fatalf("the web UI shows %d connections, want 1", len(connections))
	}

	shown, _ := connections[0].(map[string]any)
	expect(t, "application shown in the web UI", shown["application"], "dg")
}

func TestApp_SessionFactsFollowSets(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	place := "select current_database() as a, current_schemas(false) as b"

	client.Query("SET search_path TO app")

	before := len(s.fake.Statements())

	expect(t, "schemas after a set", texts(client.Query(place).Rows), [][]string{{"app", "{app}"}})
	expect(t, "statements to learn the new state", len(s.fake.Statements())-before, 1)
	expect(t, "schemas asked again", texts(client.Query(place).Rows), [][]string{{"app", "{app}"}})
	expect(t, "statements for the second ask", len(s.fake.Statements())-before, 1)

	client.Query("begin")

	inTx := len(s.fake.Statements())

	client.Query("SHOW TRANSACTION ISOLATION LEVEL")
	expect(t, "statements for a question inside a transaction", len(s.fake.Statements())-inTx, 1)
}

func TestApp_KeepAlive(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	before := s.fake.Sockets()
	client := s.connect()

	for range 5 {
		client.Query("select many")
	}

	if opened := s.fake.Sockets() - before; opened > lanes+1 {
		t.Errorf("opened %d connections to pgAdmin, want one per lane", opened)
	}
}

func TestApp_FetchRest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		isPaged    bool
		isWindowed bool
		expected   int
	}{
		{name: "in one call where pgadmin can", expected: 1},
		{name: "page by page on an old pgadmin", isPaged: true, expected: 3},
		{name: "by row numbers since pgadmin 8.13", isWindowed: true, expected: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := start(t, nil)
			s.fake.SetPaged(tt.isPaged)
			s.fake.SetWindowed(tt.isWindowed)

			client := s.connect()
			rows := client.Query("select many").Rows
			expect(t, "rows", len(rows), pgadmintest.Many)
			expect(t, "last row", *rows[len(rows)-1][0], strconv.Itoa(pgadmintest.Many))

			fetches := 0

			for _, call := range s.fake.Calls() {
				if strings.Contains(call.Path, "/fetch") {
					fetches++
				}
			}

			expect(t, "fetch calls", fetches, tt.expected)
			expect(t, "rows of a short result", len(client.Query("select two").Rows), 2)
			expect(t, "kinds of an update", client.Query("update t set x = 1").Kinds, "CZ")
		})
	}
}

func TestApp_ServerWithoutASavedPassword(t *testing.T) {
	t.Parallel()

	fake := pgadmintest.New(t, pgadmintest.Server{ID: 9, Label: "locked", Database: "postgres", IsLocked: true})
	s := startOn(t, fake, t.TempDir(), nil)
	logins := fake.Logins()

	_, refusal := pgwiretest.Connect(t, s.postgres, "locked", "", proxyPassword)
	if !strings.Contains(refusal["M"], "no working password for server 'locked'") || refusal["H"] == "" {
		t.Errorf("a server without a saved password is refused with %q, hint %q", refusal["M"], refusal["H"])
	}

	expect(t, "sqlstate, which must not look like a wrong proxy password", refusal["C"], "08006")

	if extra := fake.Logins() - logins; extra > 1 {
		t.Errorf("signed in to pgAdmin %d more times over a server password", extra)
	}
}

func TestApp_LanesRunInParallel(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	for range 3 {
		s.connect()
	}

	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`on test\[(\d)\]`).FindAllStringSubmatch(s.log.String(), -1) {
		used[m[1]] = true
	}

	expect(t, "lanes the clients are spread over", len(used), lanes)
}

func TestApp_ExpiredTokenIsRenewed(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	logins := s.fake.Logins()

	s.fake.ExpireToken()
	expect(t, "kinds after the token expired", client.Query("select two").Kinds, "TDDCZ")
	expect(t, "new logins for a new token", s.fake.Logins()-logins, 0)
}

func TestApp_ShutdownClosesBackends(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	s.connect()
	s.stop()

	closed := 0

	for _, call := range s.fake.Calls() {
		if call.Method == http.MethodDelete && strings.HasPrefix(call.Path, "/sqleditor/close/") {
			closed++
		}
	}

	expect(t, "query tools closed on shutdown", closed, 1)
}

func TestApp_CancelRequestStopsTheStatement(t *testing.T) {
	t.Parallel()

	s := start(t, nil)
	client := s.connect()
	answers := make(chan pgwiretest.Answer, 1)

	go func() { answers <- client.Query("select slow") }()

	s.eventually("the statement runs", func() bool { return s.started("select slow") == 1 })
	client.Cancel(s.postgres)

	canceled := <-answers
	expect(t, "sqlstate of a canceled statement", canceled.Failure["C"], "57014")
	expect(t, "kinds of the next select", client.Query("select two").Kinds, "TDDCZ")
}

func TestApp_Psql(t *testing.T) {
	t.Parallel()

	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql is not installed")
	}

	s := start(t, nil)
	host, port, _ := strings.Cut(s.postgres, ":")
	target := fmt.Sprintf("host=%s port=%s user=main dbname=app", host, port)

	command := exec.CommandContext(t.Context(), psql, target, "-X", "-At", "-c", "select two", "-c", "select * from nope")

	command.Env = append(os.Environ(), "PGPASSWORD="+proxyPassword, "PGSSLMODE=disable")

	var stdout, stderr bytes.Buffer

	command.Stdout, command.Stderr = &stdout, &stderr
	_ = command.Run()

	expect(t, "psql output", stdout.String(), "1|t|\n2|f|x\n")

	if !strings.Contains(stderr.String(), `relation "nope" does not exist`) {
		t.Errorf("psql reported %q", stderr.String())
	}
}

func TestApp_EncryptionIsDeclined(t *testing.T) {
	t.Parallel()

	s := start(t, nil)

	var dialer net.Dialer

	conn, err := dialer.DialContext(t.Context(), "tcp", s.postgres)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 0xD2, 0x16, 0x2F}); err != nil {
		t.Fatal(err)
	}

	answer := make([]byte, 1)
	if _, err := io.ReadFull(conn, answer); err != nil || answer[0] != 'N' {
		t.Errorf("an SSLRequest is answered with %q, %v, want N", answer, err)
	}
}

func TestApp_ServerCursorPreferenceIsUndone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		isWindowed bool
		expected   int
	}{
		{name: "asked once where pgadmin has no such switch", isWindowed: false, expected: 1},
		{name: "switched off for every query tool on pgadmin 9", isWindowed: true, expected: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := start(t, nil)
			s.fake.SetWindowed(tt.isWindowed)

			for range 3 {
				expect(t, "kinds", s.connect().Query("select two").Kinds, "TDDCZ")
			}

			switched := 0

			for _, call := range s.fake.Calls() {
				if strings.HasPrefix(call.Path, "/sqleditor/server_cursor/") {
					expect(t, "value sent", call.Body, "false")

					switched++
				}
			}

			expect(t, "calls to the switch", switched, tt.expected)
		})
	}
}
