package pgadmin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/event"
	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	callTimeout     = 120 * time.Second
	csrfHeader      = "X-pgA-CSRFToken"
	infoToolGone    = "DATAGRID_TRANSACTION_REQUIRED"
	infoConnectLost = "CONNECTION_LOST"
)

var (
	csrfToken  = regexp.MustCompile(`pgAdmin\['csrf_token'\] = '([^']+)'`)
	loginToken = regexp.MustCompile(`(?:csrfToken": |name="csrf_token" type="hidden" value=)"([^"]+)"`)
	unsafeName = regexp.MustCompile(`[^\w.-]+`)
	lenient    = json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
)

// envelope is the frame of every JSON answer of pgAdmin.
type envelope struct {
	Success  *int           `json:"success"`
	ErrorMsg string         `json:"errormsg"`
	Info     string         `json:"info"`
	Result   jsontext.Value `json:"result"`
	Data     jsontext.Value `json:"data"`
}

// call is one request to pgAdmin's API.
type call struct {
	method   string
	path     string
	body     any
	priority port.Priority
	isSafe   bool
}

type savedCookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// lane is one pgAdmin login: its cookies, its token and one request at a time.
type lane struct {
	client    *Client
	index     int
	gate      *turnstile
	http      *http.Client
	jar       *cookiejar.Jar
	mu        sync.Mutex
	csrf      string
	isAuthed  bool
	tools     int
	connected map[nodeID]bool
}

func newLane(client *Client, index int) (*lane, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("creating a cookie jar: %w", err)
	}

	l := &lane{client: client, index: index, gate: newTurnstile(1, 0), jar: jar, connected: map[nodeID]bool{}}
	l.http = &http.Client{
		Jar:       jar,
		Transport: client.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	l.restore()

	return l, nil
}

func (l *lane) String() string {
	return fmt.Sprintf("%s[%d]", l.client.name, l.index)
}

// do sends one API call, signing in first when the login or its token expired.
func (l *lane) do(ctx context.Context, c call) (*envelope, error) {
	if err := l.gate.enter(ctx, c.priority); err != nil {
		return nil, err
	}
	defer l.gate.leave()

	if err := l.client.limit.enter(ctx, c.priority); err != nil {
		return nil, err
	}
	defer l.client.limit.leave()

	started := time.Now()
	status, raw, err := l.exchange(ctx, c)
	took := time.Since(started)

	if denied, isDenied := errors.AsType[*port.PgError](err); isDenied {
		return nil, denied
	}

	answer, verdict := l.judge(c, status, raw, err)
	l.client.observe(took, err != nil || (answer == nil && status >= http.StatusInternalServerError))
	l.client.log.Info(
		event.Call,
		event.KeyLane, l.String(),
		event.KeyMethod, c.method,
		event.KeyPath, c.path,
		event.KeyStatus, outcome(status, err),
		event.KeyTook, took,
	)

	return answer, verdict
}

func (l *lane) exchange(ctx context.Context, c call) (status int, raw []byte, err error) {
	for range 2 {
		if !l.isAuthed {
			if err := l.authenticate(ctx); err != nil {
				return 0, nil, err
			}
		}

		request, err := l.jsonRequest(ctx, c)
		if err != nil {
			return 0, nil, err
		}

		status, _, raw, err = l.send(request)
		if err != nil || !isTurnedAway(status, raw) {
			return status, raw, err
		}

		l.isAuthed = false
	}

	return status, raw, nil
}

// judge decides what an answer means: data, a refused statement, or a lost session.
func (l *lane) judge(c call, status int, raw []byte, err error) (*envelope, error) {
	name := l.client.name
	if err != nil {
		return nil, lost(c.isSafe, "pgAdmin '%s' did not answer (%v); reconnect", name, err)
	}

	var answer envelope

	isObject := len(raw) > 0 && raw[0] == '{'
	if !isObject || json.Unmarshal(raw, &answer, lenient) != nil {
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return nil, refused(fmt.Sprintf("pgAdmin '%s': HTTP %d for %s", name, status, c.path))
		}

		return nil, lost(c.isSafe, "pgAdmin '%s' did not answer (%d); reconnect", name, status)
	}

	hasFailed := answer.Success != nil && *answer.Success == 0
	if status < http.StatusBadRequest && !hasFailed {
		return &answer, nil
	}

	if prompt := promptOf(&answer); prompt != nil {
		return &answer, prompt
	}

	message := cmpOr(answer.ErrorMsg, fmt.Sprintf("pgAdmin: HTTP %d", status))
	if answer.Info == infoToolGone || answer.Info == infoConnectLost {
		return &answer, lost(c.isSafe, "%s", message)
	}

	return &answer, refused(message)
}

// authenticate makes sure the lane holds a login and its CSRF token.
func (l *lane) authenticate(ctx context.Context) error {
	hasToken, err := l.fetchToken(ctx)
	if err != nil {
		return err
	}

	if !hasToken {
		if err := l.login(ctx); err != nil {
			return err
		}

		if err := l.visit(ctx); err != nil {
			return err
		}

		if hasToken, err = l.fetchToken(ctx); err != nil {
			return err
		}
	}

	if !hasToken {
		return refused(fmt.Sprintf("pgAdmin '%s': login failed", l.client.name))
	}

	l.persist()
	l.isAuthed = true

	return nil
}

// visit opens the main page once: an account nobody has used in a browser has no preferences before that.
func (l *lane) visit(ctx context.Context) error {
	request, err := l.plainRequest(ctx, http.MethodGet, "/browser/", nil)
	if err != nil {
		return err
	}

	_, _, _, err = l.send(request)

	return err
}

func (l *lane) fetchToken(ctx context.Context) (bool, error) {
	request, err := l.plainRequest(ctx, http.MethodGet, "/browser/js/utils.js", nil)
	if err != nil {
		return false, err
	}

	status, _, body, err := l.send(request)
	if err != nil {
		return false, err
	}

	m := csrfToken.FindSubmatch(body)
	if status != http.StatusOK || m == nil {
		return false, nil
	}

	l.csrf = string(m[1])

	return true, nil
}

func (l *lane) login(ctx context.Context) error {
	name := l.client.name
	l.client.log.Info("  http " + l.String() + " logging in as " + l.client.email)
	l.forget()

	page, err := l.plainRequest(ctx, http.MethodGet, "/login", nil)
	if err != nil {
		return err
	}

	_, _, body, err := l.send(page)
	if err != nil {
		return err
	}

	m := loginToken.FindSubmatch(body)
	if m == nil {
		return refused(fmt.Sprintf("pgAdmin '%s': no csrfToken on the login page (is the URL right?)", name))
	}

	form := url.Values{
		"csrf_token":      {string(m[1])},
		"email":           {l.client.email},
		"password":        {l.client.password},
		"language":        {"en"},
		"internal_button": {"Login"},
	}

	submit, err := l.plainRequest(ctx, http.MethodPost, "/authenticate/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}

	submit.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	status, header, _, err := l.send(submit)
	if err != nil {
		return err
	}

	if status != http.StatusFound || strings.Contains(header.Get("Location"), "/login") {
		return refused(fmt.Sprintf("pgAdmin '%s': login rejected (%d); check email/password", name, status))
	}

	return nil
}

func (l *lane) jsonRequest(ctx context.Context, c call) (*http.Request, error) {
	if c.body == nil {
		return l.plainRequest(ctx, c.method, c.path, nil)
	}

	payload, err := json.Marshal(c.body)
	if err != nil {
		return nil, fmt.Errorf("encoding a pgAdmin request: %w", err)
	}

	request, err := l.plainRequest(ctx, c.method, c.path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}

	request.Header.Set("Content-Type", "application/json")

	return request, nil
}

func (l *lane) plainRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, l.client.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("building a pgAdmin request: %w", err)
	}

	request.Header.Set("Referer", l.client.base+"/browser/")

	if l.csrf != "" {
		request.Header.Set(csrfHeader, l.csrf)
	}

	return request, nil
}

func (l *lane) send(request *http.Request) (status int, header http.Header, body []byte, err error) {
	ctx, cancel := context.WithTimeout(request.Context(), callTimeout)
	defer cancel()

	response, err := l.http.Do(request.WithContext(ctx))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("calling pgAdmin: %w", err)
	}
	defer response.Body.Close()

	body, err = io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("reading pgAdmin's answer: %w", err)
	}

	return response.StatusCode, response.Header, body, nil
}

// forget drops the login; pgAdmin forgets its server connections with it.
func (l *lane) forget() {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return
	}

	l.jar, l.http.Jar, l.csrf = jar, jar, ""

	l.mu.Lock()
	l.connected = map[nodeID]bool{}
	l.mu.Unlock()
}

func (l *lane) cookieFile() string {
	return fmt.Sprintf("cookies/%s.%d.json", unsafeName.ReplaceAllString(l.client.name, "_"), l.index)
}

func (l *lane) restore() {
	if l.client.storage == nil {
		return
	}

	data, err := l.client.storage.Read(l.cookieFile())
	if err != nil {
		return
	}

	var saved []savedCookie
	if json.Unmarshal(data, &saved) != nil {
		return
	}

	cookies := make([]*http.Cookie, 0, len(saved))
	for _, c := range saved {
		//nolint:gosec // a cookie put back into the bridge's own jar, never sent to a browser
		cookies = append(cookies, &http.Cookie{Name: c.Name, Value: c.Value, Path: "/"})
	}

	l.jar.SetCookies(l.client.site, cookies)
}

func (l *lane) persist() {
	if l.client.storage == nil {
		return
	}

	saved := []savedCookie{}
	for _, c := range l.jar.Cookies(l.client.site) {
		saved = append(saved, savedCookie{Name: c.Name, Value: c.Value})
	}

	data, err := json.Marshal(saved)
	if err != nil {
		return
	}

	if err := l.client.storage.Write(l.cookieFile(), data); err != nil {
		l.client.log.Info(event.Problem, event.KeyText, err.Error())
	}
}

func (l *lane) isConnected(server nodeID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.connected[server]
}

func (l *lane) setConnected(server nodeID, isConnected bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if isConnected {
		l.connected[server] = true

		return
	}

	delete(l.connected, server)
}

// promptOf explains an answer with which pgAdmin asks the person in the browser for a server's password.
func promptOf(answer *envelope) *port.PgError {
	var asked struct {
		Server string `json:"server_label"`
		Reason string `json:"errmsg"`
		IsAsk  bool   `json:"prompt_password"`
	}

	isObject := len(answer.Result) > 0 && answer.Result[0] == '{'
	if isObject {
		// an answer of another shape asks for nothing
		_ = json.Unmarshal(answer.Result, &asked, lenient)
	}

	if !asked.IsAsk {
		return nil
	}

	message := fmt.Sprintf("pgAdmin has no working password for server '%s'", asked.Server)
	if asked.Reason != "" {
		message += ": " + asked.Reason
	}

	return &port.PgError{
		Severity: severityError,
		Code:     codeConnection,
		Message:  message,
		Hint:     "Connect to the server in pgAdmin once and tick Save Password.",
	}
}

// isTurnedAway reports an answer pgAdmin gives before running the request: the login or its token expired.
func isTurnedAway(status int, body []byte) bool {
	isRedirect := status == http.StatusMovedPermanently || status == http.StatusFound
	isBadToken := status == http.StatusBadRequest && bytes.Contains(body, []byte("CSRF"))

	isSignedOut := status == http.StatusUnauthorized && !bytes.Contains(body, []byte(`"prompt_password"`))

	return isRedirect || isSignedOut || isBadToken
}

func outcome(status int, err error) string {
	if err != nil {
		return err.Error()
	}

	return strconv.Itoa(status)
}
