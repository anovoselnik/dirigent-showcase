package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anovoselnik/dirigent/apps/worker/internal/credentials"
	workerv1 "github.com/anovoselnik/dirigent/apps/worker/internal/generated"
	"github.com/anovoselnik/dirigent/apps/worker/internal/testenv"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

// Tests never read or write the developer's keyring or machine login, nor
// run the developer's shell startup files.
func TestMain(m *testing.M) {
	newMachineLoginStore = func() (machineLoginStore, error) { return &memoryMachineLogins{}, nil }
	os.Exit(testenv.RunWithStartupFreeShell(m))
}

type memoryMachineLogins struct {
	mu     sync.Mutex
	logins map[string]string
}

func (store *memoryMachineLogins) SaveMachineLogin(origin, login string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.logins == nil {
		store.logins = map[string]string{}
	}
	store.logins[origin] = login
	return nil
}

func (store *memoryMachineLogins) LoadMachineLogin(origin string) (string, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if login, ok := store.logins[origin]; ok {
		return login, nil
	}
	return "", credentials.ErrNoMachineLogin
}

func (store *memoryMachineLogins) DeleteMachineLogin(origin string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	delete(store.logins, origin)
	return nil
}

func useMachineLogins(t *testing.T, store *memoryMachineLogins) {
	t.Helper()
	previous := newMachineLoginStore
	newMachineLoginStore = func() (machineLoginStore, error) { return store, nil }
	t.Cleanup(func() { newMachineLoginStore = previous })
}

const (
	testDeviceToken  = "device-token-device-token-device-token-1234"
	testMachineLogin = "dgm_v1_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// fakeCoordinator answers the machine login endpoints the way Rails does.
type fakeCoordinator struct {
	t               *testing.T
	mu              sync.Mutex
	exchange        []string // responses in order: pending, complete, gone
	valid           map[string]bool
	protocol        string
	started         int
	polls           int
	cancelled       bool
	revoked         []string
	startName       string
	unavailable     bool
	startedProtocol string
}

func newFakeCoordinator(t *testing.T) (*fakeCoordinator, *httptest.Server) {
	coordinator := &fakeCoordinator{t: t, valid: map[string]bool{}, protocol: string(workerv1.CurrentProtocolVersion)}
	server := httptest.NewServer(coordinator)
	t.Cleanup(server.Close)
	return coordinator, server
}

func (c *fakeCoordinator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	workerError := func(status int, code, message string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message, "request_id": "request-1", "retryable": false}})
	}
	if c.unavailable {
		workerError(http.StatusServiceUnavailable, "temporarily_unavailable", "down")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /worker/v1/machine-login-requests":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		c.started++
		c.startName, c.startedProtocol = body["name"], body["protocol_version"]
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"device_token": testDeviceToken, "code": "0123456789AB", "expires_in": 3, "interval": 1, "verification_path": "/machine-login"})
	case "POST /worker/v1/machine-login-requests/exchange":
		if bearer != testDeviceToken {
			c.t.Error("exchange without device token")
		}
		c.polls++
		next := "gone"
		if len(c.exchange) > 0 {
			next, c.exchange = c.exchange[0], c.exchange[1:]
		}
		switch next {
		case "pending":
			json.NewEncoder(w).Encode(map[string]string{"status": "pending"})
		case "complete":
			c.valid[testMachineLogin] = true
			json.NewEncoder(w).Encode(map[string]string{"status": "complete", "machine_login": testMachineLogin})
		default:
			workerError(http.StatusNotFound, "not_found", "Login code expired, was cancelled or was already used; run `dirigent login` again")
		}
	case "DELETE /worker/v1/machine-login-requests":
		if bearer != testDeviceToken {
			c.t.Error("cancel without device token")
		}
		c.cancelled = true
		w.WriteHeader(http.StatusNoContent)
	case "GET /worker/v1/machine-login":
		if !c.valid[bearer] {
			workerError(http.StatusUnauthorized, "unauthenticated", "Machine login is invalid or was revoked; run `dirigent login`")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"protocol_version": c.protocol, "user": map[string]string{"email_address": "operator@example.com"},
			"organizations": []map[string]any{{"id": 1, "name": "Acme", "slug": "acme"}}, "machine_login": map[string]string{"name": "build-box", "created_at": "2026-11-12T10:00:00Z"}})
	case "DELETE /worker/v1/machine-login":
		if !c.valid[bearer] {
			workerError(http.StatusUnauthorized, "unauthenticated", "Machine login is invalid or was revoked; run `dirigent login`")
			return
		}
		delete(c.valid, bearer)
		c.revoked = append(c.revoked, bearer)
		w.WriteHeader(http.StatusNoContent)
	default:
		c.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func stubBrowser(t *testing.T, opened *[]string) {
	t.Helper()
	previous := openBrowser
	openBrowser = func(_ context.Context, address string) error {
		*opened = append(*opened, address)
		return errors.New("no browser")
	}
	t.Cleanup(func() { openBrowser = previous })
	previousName := machineName
	machineName = func() (string, error) { return " build-box\n", nil }
	t.Cleanup(func() { machineName = previousName })
}

func runLogin(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(""), &output)
	return output.String(), err
}

func assertNoSecrets(t *testing.T, output string, err error) {
	t.Helper()
	for _, secret := range []string{testMachineLogin, testDeviceToken} {
		if strings.Contains(output, secret) || err != nil && strings.Contains(err.Error(), secret) {
			t.Fatalf("secret exposed: %q %v", output, err)
		}
	}
}

func TestLoginConfirmsInTheBrowserAndStoresTheLogin(t *testing.T) {
	coordinator, server := newFakeCoordinator(t)
	coordinator.exchange = []string{"pending", "complete"}
	store := &memoryMachineLogins{}
	useMachineLogins(t, store)
	var opened []string
	stubBrowser(t, &opened)

	output, err := runLogin(t, "login", "--api-origin", server.URL+"/")
	assertNoSecrets(t, output, err)
	if err != nil {
		t.Fatalf("login: %v\n%s", err, output)
	}
	for _, want := range []string{server.URL + "/machine-login", "Login code: 0123456789AB", "Signed in to " + server.URL + " as operator@example.com", "Administers: Acme", "Open the URL above on another device"} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	if len(opened) != 1 || opened[0] != server.URL+"/machine-login" {
		t.Errorf("browser opened %v", opened)
	}
	if coordinator.startName != "build-box" || coordinator.startedProtocol != string(workerv1.CurrentProtocolVersion) {
		t.Errorf("start sent name %q protocol %q", coordinator.startName, coordinator.startedProtocol)
	}
	if coordinator.cancelled {
		t.Error("completed login request was cancelled")
	}
	if login, _ := store.LoadMachineLogin(server.URL); login != testMachineLogin {
		t.Fatalf("stored login %q", login)
	}

	// A usable login is reported without a new browser visit.
	output, err = runLogin(t, "login", "--api-origin", server.URL)
	assertNoSecrets(t, output, err)
	if err != nil || !strings.Contains(output, "Already signed in to "+server.URL+" as operator@example.com") {
		t.Fatalf("second login: %v\n%s", err, output)
	}
	if coordinator.started != 1 || len(opened) != 1 {
		t.Fatalf("second login started %d requests and opened %v", coordinator.started, opened)
	}
}

func TestLoginReplacesARevokedLogin(t *testing.T) {
	coordinator, server := newFakeCoordinator(t)
	coordinator.exchange = []string{"complete"}
	store := &memoryMachineLogins{}
	store.SaveMachineLogin(server.URL, "dgm_v1_revoked")
	useMachineLogins(t, store)
	var opened []string
	stubBrowser(t, &opened)

	output, err := runLogin(t, "login", "--api-origin", server.URL)
	if err != nil || !strings.Contains(output, "no longer works") || coordinator.started != 1 {
		t.Fatalf("login after revocation: %v started=%d\n%s", err, coordinator.started, output)
	}
	if login, _ := store.LoadMachineLogin(server.URL); login != testMachineLogin {
		t.Fatalf("stored login %q", login)
	}
}

func TestLoginFailureBoundaries(t *testing.T) {
	for _, scenario := range []string{"expired", "deadline", "unconfirmed", "unreachable-check", "other-protocol"} {
		t.Run(scenario, func(t *testing.T) {
			coordinator, server := newFakeCoordinator(t)
			store := &memoryMachineLogins{}
			useMachineLogins(t, store)
			var opened []string
			stubBrowser(t, &opened)
			switch scenario {
			case "expired":
				coordinator.exchange = []string{"pending", "gone"}
			case "deadline":
				coordinator.exchange = []string{"pending", "pending", "pending", "pending", "pending"}
			case "unconfirmed":
				coordinator.exchange = []string{"complete"}
				coordinator.protocol = "2020-01-01"
			case "unreachable-check":
				store.SaveMachineLogin(server.URL, testMachineLogin)
				coordinator.unavailable = true
			case "other-protocol":
				store.SaveMachineLogin(server.URL, testMachineLogin)
				coordinator.valid[testMachineLogin] = true
				coordinator.protocol = "2020-01-01"
			}
			output, err := runLogin(t, "login", "--api-origin", server.URL)
			assertNoSecrets(t, output, err)
			if err == nil {
				t.Fatalf("login succeeded:\n%s", output)
			}
			switch scenario {
			case "expired", "deadline":
				if !strings.Contains(err.Error(), "dirigent login") || !coordinator.cancelled {
					t.Errorf("error %v cancelled=%v", err, coordinator.cancelled)
				}
				if _, loadErr := store.LoadMachineLogin(server.URL); !errors.Is(loadErr, credentials.ErrNoMachineLogin) {
					t.Error("failed login stored a login")
				}
			case "unconfirmed":
				if _, loadErr := store.LoadMachineLogin(server.URL); !errors.Is(loadErr, credentials.ErrNoMachineLogin) {
					t.Error("a login the coordinator did not confirm was stored")
				}
				if len(coordinator.revoked) != 1 || coordinator.revoked[0] != testMachineLogin {
					t.Errorf("unconfirmed login left active: revoked %d", len(coordinator.revoked))
				}
			case "unreachable-check", "other-protocol":
				if coordinator.started != 0 || len(opened) != 0 {
					t.Error("an unverifiable stored login started a new browser login")
				}
				if login, _ := store.LoadMachineLogin(server.URL); login != testMachineLogin {
					t.Error("stored login was discarded")
				}
				if scenario == "other-protocol" && !strings.Contains(err.Error(), "protocol revision") {
					t.Errorf("protocol mismatch error: %v", err)
				}
			}
		})
	}
}

func TestLoginRejectsUnsafeOrigins(t *testing.T) {
	useMachineLogins(t, &memoryMachineLogins{})
	for _, origin := range []string{"http://dirigent.example", "https://dirigent.example/path", "https://user@dirigent.example"} {
		if _, err := runLogin(t, "login", "--api-origin", origin); err == nil || !strings.Contains(err.Error(), "--api-origin") {
			t.Errorf("%s: %v", origin, err)
		}
	}
	if _, err := runLogin(t, "login", "extra"); err == nil {
		t.Error("unexpected argument accepted")
	}
}

func TestLogoutRevokesAndRemovesTheLogin(t *testing.T) {
	coordinator, server := newFakeCoordinator(t)
	store := &memoryMachineLogins{}
	useMachineLogins(t, store)

	output, err := runLogin(t, "logout", "--api-origin", server.URL)
	if err != nil || !strings.Contains(output, "Not signed in") {
		t.Fatalf("logout without login: %v %s", err, output)
	}

	store.SaveMachineLogin(server.URL, testMachineLogin)
	coordinator.valid[testMachineLogin] = true
	output, err = runLogin(t, "logout", "--api-origin", server.URL)
	assertNoSecrets(t, output, err)
	if err != nil || !strings.Contains(output, "Signed out of "+server.URL) || len(coordinator.revoked) != 1 {
		t.Fatalf("logout: %v revoked=%d %s", err, len(coordinator.revoked), output)
	}
	if _, err := store.LoadMachineLogin(server.URL); !errors.Is(err, credentials.ErrNoMachineLogin) {
		t.Fatal("local login kept after logout")
	}

	// A login the coordinator already revoked is only removed locally.
	store.SaveMachineLogin(server.URL, "dgm_v1_revoked")
	if _, err := runLogin(t, "logout", "--api-origin", server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadMachineLogin(server.URL); !errors.Is(err, credentials.ErrNoMachineLogin) {
		t.Fatal("revoked login kept locally")
	}

	// Without the coordinator the login is kept so logout can be retried.
	store.SaveMachineLogin(server.URL, testMachineLogin)
	coordinator.unavailable = true
	if _, err := runLogin(t, "logout", "--api-origin", server.URL); err == nil {
		t.Fatal("logout succeeded without revoking")
	}
	if login, _ := store.LoadMachineLogin(server.URL); login != testMachineLogin {
		t.Fatal("unrevoked login removed")
	}
}

func TestMachineNameIsBoundedAndPrintable(t *testing.T) {
	previous := machineName
	t.Cleanup(func() { machineName = previous })
	for input, want := range map[string]string{" box\t\n": "box", "": "unnamed machine", strings.Repeat("é", 80): strings.Repeat("é", 50)} {
		machineName = func() (string, error) { return input, nil }
		if got := currentMachineName(); got != want {
			t.Errorf("%q: got %q", input, got)
		}
	}
	machineName = func() (string, error) { return "", errors.New("no hostname") }
	if got := currentMachineName(); got != "unnamed machine" {
		t.Errorf("hostname failure: %q", got)
	}
}

// Commands that talk to a coordinator need this machine's login to it, and
// say how to sign in when it is missing.
func TestSignedInClientNeedsTheMachineLogin(t *testing.T) {
	store := &memoryMachineLogins{}
	useMachineLogins(t, store)
	for origin, want := range map[string]string{
		defaultSetupAPIOrigin:      "run `dirigent login`.",
		"https://dirigent.example": "run `dirigent login --api-origin https://dirigent.example`.",
	} {
		_, _, err := signedInClient(origin)
		if !errors.Is(err, workerapi.ErrSignedOut) || !strings.HasSuffix(err.Error(), want) {
			t.Fatalf("missing login error = %v; want %q", err, want)
		}
	}
	store.SaveMachineLogin("https://dirigent.example", "stored-machine-login")
	client, login, err := signedInClient("https://dirigent.example")
	if err != nil || client == nil || login != "stored-machine-login" {
		t.Fatalf("signed-in client = %v, %q, %v", client, login, err)
	}
}

// Run by Rails' browser system test against its real HTTP server: the user
// confirms the printed code in the browser, then the worker checks the login,
// finds it on a second run, and logs out.
func TestBrowserLoginRailsSeam(t *testing.T) {
	origin := os.Getenv("DIRIGENT_LOGIN_TEST_ORIGIN")
	if origin == "" {
		t.Skip("Rails browser seam only")
	}
	store := &memoryMachineLogins{}
	useMachineLogins(t, store)
	previous := openBrowser
	openBrowser = func(context.Context, string) error { return errors.New("headless test") }
	t.Cleanup(func() { openBrowser = previous })
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, command := range []string{"login", "login", "logout"} {
		if err := run(ctx, []string{command, "--api-origin", origin}, strings.NewReader(""), os.Stdout); err != nil {
			t.Fatal(err)
		}
	}
}
