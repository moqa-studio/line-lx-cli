package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// codeHub is a hub that signs in with a code: its token endpoint answers a code's polls from answers, in turn.
type codeHub struct {
	*httptest.Server
	mu           sync.Mutex
	device       bool     // it announces a device authorization endpoint
	verification string   // the page it says to enter the code on; "" for its own /device
	answers      []string // the token endpoint's error for each poll; "" means approved
	registered   map[string]any
	asked        url.Values // the request for a code
	polls        []url.Values
	browser      bool // a browser sign-in reached its token endpoint
	revoked      string
}

func newCodeHub(t *testing.T, device bool, answers ...string) *codeHub {
	t.Helper()
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LINE_LX_TOKEN", "")
	h := &codeHub{device: device, answers: answers}
	h.Server = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.Close)
	waits := deviceWait
	t.Cleanup(func() { deviceWait = waits })
	deviceWait = func(time.Duration) {}
	return h
}

func (h *codeHub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	tokens := map[string]any{"access_token": "new", "refresh_token": "new-r", "expires_in": 3600}
	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server":
		doc := map[string]string{"issuer": h.URL, "authorization_endpoint": h.URL + "/authorize", "token_endpoint": h.URL + "/token",
			"registration_endpoint": h.URL + "/register", "revocation_endpoint": h.URL + "/revoke"}
		if h.device {
			doc["device_authorization_endpoint"] = h.URL + "/device/code"
		}
		_ = json.NewEncoder(w).Encode(doc)
	case "/register":
		_ = json.NewDecoder(r.Body).Decode(&h.registered)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "new-client"})
	case "/device/code":
		_ = r.ParseForm()
		h.asked = r.PostForm
		page := h.verification
		if page == "" {
			page = h.URL + "/device"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-code", "user_code": "WDJBMJHT",
			"verification_uri": page, "expires_in": 600, "interval": 5})
	case "/token":
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != deviceGrant {
			h.browser = true
			_ = json.NewEncoder(w).Encode(tokens)
			return
		}
		h.polls = append(h.polls, r.PostForm)
		answer := "expired_token"
		if len(h.answers) > 0 {
			answer, h.answers = h.answers[0], h.answers[1:]
		}
		if answer != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": answer, "error_description": "said the hub"})
			return
		}
		_ = json.NewEncoder(w).Encode(tokens)
	case "/revoke":
		_ = r.ParseForm()
		h.revoked = r.PostForm.Get("token")
	case "/api/me":
		_ = json.NewEncoder(w).Encode(map[string]any{"user": map[string]string{"name": "Ada", "email": "ada@moqa.studio"},
			"org": map[string]string{"name": "Moqa"}})
	}
}

// playBrowser signs in when line-lx opens the browser, and fails the test if the code was expected instead.
func playBrowser(t *testing.T) {
	browser := openBrowser
	t.Cleanup(func() { openBrowser = browser })
	openBrowser = func(u string) {
		asked, _ := url.Parse(u)
		back := asked.Query().Get("redirect_uri") + "?" + url.Values{"code": {"c"}, "state": {asked.Query().Get("state")}}.Encode()
		go func() {
			if res, err := http.Get(back); err == nil {
				res.Body.Close()
			}
		}()
	}
}

// notRemote makes this machine one with its own browser, whatever the test runs on.
func notRemote(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
}

func TestLoginWithACode(t *testing.T) {
	notRemote(t)
	h := newCodeHub(t, true, "authorization_pending", "slow_down", "authorization_pending", "")
	var waits []time.Duration
	deviceWait = func(d time.Duration) { waits = append(waits, d) }
	if err := saveCreds(h.URL, &creds{ClientID: "old-client", RefreshToken: "old-r", Resource: h.URL + "/api"}); err != nil {
		t.Fatal(err)
	}

	var err error
	out := captureStdout(t, func() { _, err = login(h.URL, true) })
	if err != nil {
		t.Fatal(err)
	}

	// A client for this machine and the device grant only, and a code for the hub's API.
	if grants, _ := h.registered["grant_types"].([]any); !slices.Equal(grants, []any{deviceGrant, "refresh_token"}) ||
		h.registered["redirect_uris"] != nil || h.registered["token_endpoint_auth_method"] != "none" ||
		!strings.HasPrefix(h.registered["client_name"].(string), "line-lx") {
		t.Errorf("registered %v", h.registered)
	}
	if h.asked.Get("client_id") != "new-client" || h.asked.Get("resource") != h.URL+"/api" ||
		!strings.Contains(h.asked.Get("scope"), "offline_access") {
		t.Errorf("asked for a code with %v", h.asked)
	}
	// slow_down adds 5 seconds to every later wait.
	if want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}; !slices.Equal(waits, want) {
		t.Errorf("waited %v, want %v", waits, want)
	}
	for _, p := range h.polls {
		if p.Get("device_code") != "dev-code" || p.Get("client_id") != "new-client" {
			t.Errorf("polled with %v", p)
		}
	}
	// The page and the code, never a link with the code in it.
	if !strings.Contains(out, "On any device, open   "+h.URL+"/device\n") || !strings.Contains(out, "and enter             WDJB-MJHT\n") ||
		strings.Contains(out, "WDJBMJHT") || !strings.Contains(flat(out), "✓ Sign-in Ada ada@moqa.studio · Moqa") {
		t.Errorf("output:\n%s", out)
	}
	// Kept as a browser sign-in is: saved, the hub remembered, the previous one revoked.
	if c, _ := loadCreds(h.URL); c == nil || c.AccessToken != "new" || c.RefreshToken != "new-r" || c.ClientID != "new-client" || c.Resource != h.URL+"/api" {
		t.Errorf("saved sign-in = %+v", c)
	}
	if savedHub() != h.URL || h.revoked != "old-r" {
		t.Errorf("saved hub = %q, revoked %q", savedHub(), h.revoked)
	}
	if h.browser {
		t.Error("the browser flow ran too")
	}
}

func TestLoginWithACodeThatFails(t *testing.T) {
	notRemote(t)
	for answer, want := range map[string]string{
		"access_denied": "Sign-in was denied on the approval page. If you didn't deny it, a workspace of yours may not allow signing in with a code: the page says which.",
		"expired_token": "The code expired after 10 minutes. Run `line-lx login` again.",
		"invalid_grant": "Sign-in failed: the hub refused the token request (400 invalid_grant said the hub).",
	} {
		t.Run(answer, func(t *testing.T) {
			h := newCodeHub(t, true, "authorization_pending", answer, "")
			var err error
			captureStdout(t, func() { _, err = login(h.URL, true) })
			if err == nil || err.Error() != want {
				t.Errorf("error = %v, want %q", err, want)
			}
			if len(h.polls) != 2 {
				t.Errorf("polled %d times after %s, want it to stop", len(h.polls), answer)
			}
			if _, err := loadCreds(h.URL); !errors.As(err, new(errNotSignedIn)) || savedHub() != "" {
				t.Errorf("saved something: %v, hub %q", err, savedHub())
			}
		})
	}
}

func TestCodePageMustBeTheHubs(t *testing.T) {
	notRemote(t)
	for _, page := range []func(hub string) string{
		func(string) string { return "https://evil.example/device" },
		func(string) string { return "http://127.0.0.1:1/device" },
		func(string) string { return "javascript:alert(1)" },
		func(hub string) string { return strings.Replace(hub, "://", "://user@", 1) + "/device" },
	} {
		h := newCodeHub(t, true, "")
		h.verification = page(h.URL)
		var err error
		out := captureStdout(t, func() { _, err = login(h.URL, true) })
		if err == nil || !strings.Contains(err.Error(), "isn't its own") || strings.Contains(out, "WDJB") || len(h.polls) > 0 {
			t.Errorf("page %q: %v, printed:\n%s", h.verification, err, out)
		}
	}
	srv := discoveryServer(t, func(d map[string]string) { d["device_authorization_endpoint"] = "https://evil.example/device/code" })
	if _, err := discover(srv.URL); err == nil {
		t.Error("a device authorization endpoint elsewhere was accepted")
	}
}

func TestLoginPicksTheCodeWhenTheBrowserIsElsewhere(t *testing.T) {
	// Over SSH, the code; with --device or over SSH, the browser on a hub that can't.
	for _, tc := range []struct {
		name               string
		ssh, flag, device  bool
		wantCode, wantNote bool
	}{
		{"local", false, false, true, false, false},
		{"ssh", true, false, true, true, false},
		{"--device", false, true, true, true, false},
		{"--device, hub can't", false, true, false, false, true},
		{"ssh, hub can't", true, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notRemote(t)
			if tc.ssh {
				t.Setenv("SSH_CONNECTION", "100.64.0.2 52000 100.64.0.1 22")
			}
			h := newCodeHub(t, tc.device, "")
			playBrowser(t)
			var err error
			out := captureStdout(t, func() { _, err = login(h.URL, tc.flag) })
			if err != nil {
				t.Fatal(err)
			}
			if code := len(h.polls) > 0; code != tc.wantCode || h.browser == tc.wantCode {
				t.Errorf("code: %v, browser: %v; want the code: %v", code, h.browser, tc.wantCode)
			}
			if note := strings.Contains(flat(out), "can't sign in with a code"); note != tc.wantNote {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}
