// Package pgadmintest is a stand-in for pgAdmin 7 that answers canned SQL, for tests.
package pgadmintest

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The account the fake accepts, and how many rows "select many" returns.
const (
	Email    = "admin@example.com"
	Password = "secret"
	Many     = 1500
)

const (
	firstPage     = 1000
	fetchPage     = 250
	loginToken    = "tok123"
	sessionCookie = "pga4_session"
	defaultDB     = "postgres"
	txIdle        = 0
	txActive      = 2
	txFailed      = 3
	missingTable  = "ERROR:  relation \"nope\" does not exist\nLINE 1: select * from nope\n" +
		"                      ^\nSQL state: 42P01\nCharacter: 15"
)

// Server is one server in the fake's tree.
type Server struct {
	ID          int
	Label       string
	Database    string
	IsConnected bool
	IsLocked    bool
}

// Call is one request the fake received.
type Call struct {
	Method string
	Path   string
	Body   string
}

// Fake is a running stand-in; its knobs let a test expire logins or change the schema.
type Fake struct {
	server    *httptest.Server
	mu        sync.Mutex
	servers   []Server
	databases map[string]int
	tools     map[string]*tool
	calls     []Call
	csrf      string
	session   string
	mark      string
	xid       int64
	changedAt int64
	logins    int
	sockets   int
	paged     bool
	windowed  bool
}

// New starts a fake with the given servers; it stops with the test.
func New(tb testing.TB, servers ...Server) *Fake {
	tb.Helper()

	fake := &Fake{
		servers:   servers,
		databases: map[string]int{defaultDB: 100, "app": 101},
		tools:     map[string]*tool{},
		calls:     []Call{},
		csrf:      "csrf456",
		session:   "ok",
		mark:      "100:1:1",
		xid:       1000,
		changedAt: 500,
	}
	fake.server = httptest.NewUnstartedServer(http.HandlerFunc(fake.serve))
	fake.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			fake.mu.Lock()
			fake.sockets++
			fake.mu.Unlock()
		}
	}
	fake.server.Start()
	tb.Cleanup(fake.server.Close)

	return fake
}

// URL is where the fake listens.
func (f *Fake) URL() string {
	return f.server.URL
}

// Calls returns every request received so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]Call{}, f.calls...)
}

// Statements returns the SQL of every statement started so far.
func (f *Fake) Statements() []string {
	started := []string{}

	for _, call := range f.Calls() {
		if !strings.Contains(call.Path, "/query_tool/start/") {
			continue
		}

		var body struct {
			SQL string `json:"sql"`
		}

		if json.Unmarshal([]byte(call.Body), &body) == nil {
			started = append(started, body.SQL)
		}
	}

	return started
}

// Logins returns how many times an account signed in.
func (f *Fake) Logins() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.logins
}

// Sockets returns how many TCP connections were opened.
func (f *Fake) Sockets() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.sockets
}

// ExpireToken makes every CSRF token handed out so far invalid.
func (f *Fake) ExpireToken() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.csrf += "+"
}

// ExpireLogins signs every account out and forgets their Query Tools.
func (f *Fake) ExpireLogins() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.session += "+"
	f.csrf += "+"
	f.tools = map[string]*tool{}
}

// SetPaged makes the fake refuse to return the rest of a result in one call, like an old pgAdmin.
func (f *Fake) SetPaged(isPaged bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.paged = isPaged
}

// SetWindowed makes the fake hand results out by row numbers, like pgAdmin 8.13 and later.
func (f *Fake) SetWindowed(isWindowed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.windowed = isWindowed
}

// ChangeSchema makes the catalogs look different, as after DDL.
func (f *Fake) ChangeSchema() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.changeSchema()
}

func (f *Fake) changeSchema() {
	f.xid += 10
	f.changedAt = f.xid
	f.mark = fmt.Sprintf("100:%d:%d", f.xid, f.xid)
}

// Advance moves the transaction counter forward, as other sessions' work does.
func (f *Fake) Advance(transactions int64) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.xid += transactions
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)

	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, Call{Method: r.Method, Path: r.URL.Path, Body: string(raw)})

	cookie, _ := r.Cookie(sessionCookie)
	isAuthed := cookie != nil && cookie.Value == f.session

	switch {
	case r.URL.Path == "/login":
		page(w, http.StatusOK, `<script>csrfToken": "`+loginToken+`"</script>`)
	case r.URL.Path == "/authenticate/login":
		f.login(w, string(raw))
	case !isAuthed:
		redirect(w, "/login", "")
	case r.URL.Path == "/browser/js/utils.js":
		page(w, http.StatusOK, "pgAdmin['csrf_token'] = '"+f.csrf+"';")
	case r.Method != http.MethodGet && r.Header.Get("X-pgA-CSRFToken") != f.csrf:
		page(w, http.StatusBadRequest, "<html><p>The CSRF token is invalid.</p></html>")
	default:
		f.api(w, r, raw)
	}
}

func (f *Fake) login(w http.ResponseWriter, raw string) {
	f.logins++

	form, _ := url.ParseQuery(raw)
	isRight := form.Get("email") == Email && form.Get("password") == Password

	if form.Get("csrf_token") == loginToken && isRight {
		redirect(w, "/browser/", sessionCookie+"="+f.session+"; Path=/")

		return
	}

	redirect(w, "/login", "")
}

func (f *Fake) api(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := r.URL.Path
	parts := strings.Split(strings.TrimRight(path, "/"), "/")
	last := parts[len(parts)-1]

	switch {
	case path == "/browser/server_group/nodes/":
		reply(w, http.StatusOK, ok([]map[string]any{{"_id": "1", "label": "Servers"}}))
	case path == "/browser/server/nodes/1/":
		reply(w, http.StatusOK, ok(f.serverNodes()))
	case strings.HasPrefix(path, "/browser/server/connect/") && f.isLocked(last):
		reply(w, http.StatusUnauthorized, map[string]any{"success": 0, "errormsg": "", "result": map[string]any{
			"server_label": "locked", "errmsg": "fe_sendauth: no password supplied", "prompt_password": true,
		}})
	case strings.HasPrefix(path, "/browser/server/connect/"):
		reply(w, http.StatusOK, ok(map[string]any{"connected": true}))
	case strings.HasPrefix(path, "/browser/database/nodes/"):
		reply(w, http.StatusOK, ok(f.databaseNodes()))
	case strings.HasPrefix(path, "/sqleditor/initialize/sqleditor/"):
		f.tools[parts[4]] = newTool(f.databaseOf(parts))

		reply(w, http.StatusOK, ok(map[string]any{"connId": last}))
	case strings.HasPrefix(path, "/sqleditor/close/"):
		delete(f.tools, last)
		reply(w, http.StatusOK, ok(map[string]any{}))
	case strings.HasPrefix(path, "/sqleditor/"):
		f.editor(w, parts, raw)
	default:
		reply(w, http.StatusOK, ok(map[string]any{}))
	}
}

// serverNodes mimics pgAdmin 7: node ids are strings.
func (f *Fake) serverNodes() []map[string]any {
	nodes := []map[string]any{}
	for _, server := range f.servers {
		nodes = append(nodes, map[string]any{
			"_id":       strconv.Itoa(server.ID),
			"label":     server.Label,
			"db":        server.Database,
			"connected": server.IsConnected,
		})
	}

	return nodes
}

func (f *Fake) databaseNodes() []map[string]any {
	nodes := []map[string]any{}
	for name, id := range f.databases {
		nodes = append(nodes, map[string]any{"_id": strconv.Itoa(id), "label": name})
	}

	return nodes
}

// databaseOf mimics pgAdmin 7: the name in the body is ignored, only an id in the path selects a database.
func (f *Fake) databaseOf(parts []string) string {
	if len(parts) <= 7 {
		return defaultDB
	}

	id, _ := strconv.Atoi(parts[7])
	for name, known := range f.databases {
		if known == id {
			return name
		}
	}

	return defaultDB
}

func (f *Fake) editor(w http.ResponseWriter, parts []string, raw []byte) {
	action, id := parts[2], parts[len(parts)-1]
	if action == "server_cursor" && !f.windowed {
		page(w, http.StatusNotFound, "<html>Not Found</html>")

		return
	}

	isFetchAll := action == "fetch" && len(parts) == 5

	if isFetchAll || action == "fetch_window" {
		id = parts[3]
	}

	if action == "query_tool" {
		action = "start"
	}

	current, isKnown := f.tools[id]
	if !isKnown {
		reply(w, http.StatusNotFound, map[string]any{
			"success":  0,
			"errormsg": "Transaction ID not found in the session.",
			"info":     "DATAGRID_TRANSACTION_REQUIRED",
		})

		return
	}

	switch action {
	case "start":
		var body struct {
			SQL string `json:"sql"`
		}

		_ = json.Unmarshal(raw, &body)
		current.sql, current.polled, current.rest = body.SQL, 0, nil

		reply(w, http.StatusOK, ok(map[string]any{"status": true, "result": nil}))
	case "cancel":
		current.isCanceled = true

		reply(w, http.StatusOK, ok(map[string]any{"status": true}))
	case "poll":
		f.poll(w, current)
	case "fetch":
		f.fetch(w, current, isFetchAll)
	case "fetch_window":
		f.fetchWindow(w, current, parts)
	default:
		reply(w, http.StatusOK, ok(map[string]any{}))
	}
}

func (f *Fake) poll(w http.ResponseWriter, current *tool) {
	current.polled++

	isSlow := strings.HasPrefix(strings.ToLower(current.sql), "select slow")
	if current.polled == 1 || (isSlow && !current.isCanceled) {
		reply(w, http.StatusOK, ok(map[string]any{"status": "Busy"}))

		return
	}

	if isSlow {
		current.isCanceled = false
		reply(w, http.StatusOK, ok(map[string]any{"status": "Cancel", "transaction_status": current.tx}))

		return
	}

	out := current.run(f)
	if out.failure != "" {
		reply(w, http.StatusInternalServerError, map[string]any{
			"success":  0,
			"errormsg": out.failure,
			"info":     nil,
			"data":     map[string]any{"transaction_status": current.tx},
		})

		return
	}

	data := map[string]any{"status": "Success", "transaction_status": current.tx}
	if out.notices != "" {
		data["additional_messages"] = out.notices
	}

	data["colinfo"], data["result"] = nil, out.status
	if out.columns != nil {
		f.show(data, current, out)
	}

	reply(w, http.StatusOK, ok(data))
}

// show puts the first page of rows in an answer, with the marks this version of pgAdmin leaves about the rest.
func (f *Fake) show(data map[string]any, current *tool, out outcome) {
	shown := out.rows
	if len(shown) > firstPage {
		shown, current.rest = out.rows[:firstPage], out.rows[firstPage:]
	}

	data["colinfo"], data["result"] = out.columns, shown
	if len(shown) == 0 {
		data["result"] = "SELECT 0"
	}

	if f.windowed {
		current.all = out.rows
		data["rows_affected"], data["pagination"] = len(out.rows), map[string]any{"next_page": 0}

		return
	}

	data["has_more_rows"] = current.rest != nil
}

// fetchWindow returns rows from..to; like the real one it breaks when asked past the end.
func (f *Fake) fetchWindow(w http.ResponseWriter, current *tool, parts []string) {
	from, _ := strconv.Atoi(parts[4])
	to, _ := strconv.Atoi(parts[5])

	if !f.windowed || from > len(current.all) {
		page(w, http.StatusInternalServerError, "<html>Internal Server Error</html>")

		return
	}

	rows := current.all[from-1 : min(to, len(current.all))]
	reply(w, http.StatusOK, ok(map[string]any{"result": rows, "pagination": map[string]any{"next_page": 0}}))
}

func (f *Fake) isLocked(id string) bool {
	for _, server := range f.servers {
		if strconv.Itoa(server.ID) == id {
			return server.IsLocked
		}
	}

	return false
}

func (f *Fake) fetch(w http.ResponseWriter, current *tool, isFetchAll bool) {
	if (isFetchAll && f.paged) || f.windowed {
		page(w, http.StatusNotFound, "<html>Not Found</html>")

		return
	}

	rows := current.rest
	if !isFetchAll && len(rows) > fetchPage {
		rows = rows[:fetchPage]
	}

	current.rest = current.rest[len(rows):]
	reply(w, http.StatusOK, ok(map[string]any{"result": rows, "has_more_rows": len(current.rest) > 0}))
}

func ok(data any) map[string]any {
	return map[string]any{"success": 1, "data": data}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func page(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func redirect(w http.ResponseWriter, location, cookie string) {
	w.Header().Set("Location", location)

	if cookie != "" {
		w.Header().Set("Set-Cookie", cookie)
	}

	w.WriteHeader(http.StatusFound)
}
