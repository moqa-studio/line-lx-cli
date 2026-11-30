package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// movedMachine is a machine signed in to the cloud hub's former address by an earlier line-lx: its config
// names that address, and the keychain holds a sign-in for it, still valid by its expiry.
func movedMachine(t *testing.T) {
	t.Helper()
	keyring.MockInit()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LINE_LX_HUB", "")
	t.Setenv("LINE_LX_TOKEN", "")
	if err := saveHub(formerCloudHub); err != nil {
		t.Fatal(err)
	}
	old := &creds{ClientID: "c", AccessToken: "old-token", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour), Resource: apiResource(formerCloudHub)}
	if err := saveCreds(formerCloudHub, old); err != nil {
		t.Fatal(err)
	}
}

func TestTheFormerCloudHubIsTheCloudHub(t *testing.T) {
	movedMachine(t)
	hub, err := currentHub()
	if err != nil || hub != defaultHub {
		t.Fatalf("currentHub with the former address saved = %q, %v; want %s", hub, err, defaultHub)
	}
	// The former sign-in never goes to the new address: the person is told the hub moved, and to sign in.
	tok, err := bearer(hub)
	if tok != "" || !errors.Is(err, errMovedSignIn) || !strings.Contains(err.Error(), "Run `line-lx login`") {
		t.Errorf("bearer after the move = %q, %v", tok, err)
	}
	if n := signInNotice(err); !strings.Contains(n.text, "the hub moved to app.line-lx.com") || n.fix != "Run `line-lx setup`." {
		t.Errorf("notice after the move = %+v", n)
	}
	// Signed in at the new address, the config names it; the former sign-in is forgotten at the next login.
	if err := saveHub(defaultHub); err != nil {
		t.Fatal(err)
	}
	if _, err := bearer(defaultHub); errors.Is(err, errMovedSignIn) || !errors.As(err, new(errNotSignedIn)) {
		t.Errorf("bearer once the config names the new hub = %v; want a plain 'not signed in'", err)
	}
}

func TestTheFormerCloudHubIsRefusedWhenGivenByHand(t *testing.T) {
	movedMachine(t)
	t.Setenv("LINE_LX_HUB", formerCloudHub+"/")
	if _, err := currentHub(); !errors.Is(err, errHubMovedEnv) || !strings.Contains(err.Error(), "LINE_LX_HUB="+defaultHub) {
		t.Errorf("LINE_LX_HUB set to the former address: %v", err)
	}
	if _, err := flagOrCurrentHub("HTTPS://metro-lx-moqastudio-e1425ede.koyeb.app"); !errors.Is(err, errHubMoved) {
		t.Errorf("--hub set to the former address: %v", err)
	}
	// The session notice says it, rather than nothing.
	var out strings.Builder
	_ = runNotice(claudeTarget, "dev", false, &out)
	if !strings.Contains(out.String(), "LINE_LX_HUB names the hub's former address") {
		t.Errorf("notice with LINE_LX_HUB on the former address = %q", out.String())
	}
}

// After the move, list and status say the hub moved, not merely "not signed in"; logout forgets the former sign-in,
// says so, and leaves a config naming the hub, so no command says the hub moved anymore.
func TestMovedMachineSaysSoAndLogsOut(t *testing.T) {
	movedMachine(t)
	_, err := bearer(defaultHub)
	note, _ := hubNote(statusReport{HubStatus: hubSignedOut, HubMessage: err.Error()})
	if !strings.Contains(note, "The hub moved to app.line-lx.com") || !strings.Contains(note, "line-lx login") {
		t.Errorf("note after the move = %q", note)
	}
	out := captureStdout(t, func() {
		if err := runLogout(); err != nil {
			t.Errorf("logout: %v", err)
		}
	})
	if !strings.Contains(out, "Signed out of the hub's former address, metro-lx-moqastudio-e1425ede.koyeb.app.") || strings.Contains(out, "Not signed in") {
		t.Errorf("logout after the move:\n%s", out)
	}
	if _, err := credGet(formerCloudHub); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("the former sign-in is still there: %v", err)
	}
	if savedHub() != defaultHub {
		t.Errorf("config hub = %q, want %s", savedHub(), defaultHub)
	}
	if _, err := bearer(defaultHub); errors.Is(err, errMovedSignIn) {
		t.Error("after logout, commands still say the hub moved")
	}
}

func TestAuthHeaderSendsClaudeCodeToSetup(t *testing.T) {
	movedMachine(t)
	if err := saveHub(defaultHub); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_MARKETPLACE_URL", marketplaceURL(formerCloudHub))
	var err error
	out := captureStdout(t, func() { err = runAuthHeader() })
	if out != "" || err == nil || !strings.Contains(err.Error(), "run `line-lx setup`") {
		t.Errorf("auth-header for the former address = %q, %v", out, err)
	}
}

func TestDiscoverShowsTheHubsReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		w.Write([]byte(`{"error":{"code":"hub_moved","message":"This address of the hub is retired. The hub is now at https://app.line-lx.com.\u001b[2J"}}`))
	}))
	t.Cleanup(srv.Close)
	_, err := discover(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "answered 410: This address of the hub is retired. The hub is now at https://app.line-lx.com.") ||
		strings.Contains(err.Error(), "\x1b") {
		t.Errorf("discover at a retired address: %v", err)
	}
}

// The hub's bundle is line-lx; Claude Code still has the former metro-lx enabled, from the hub's former
// address under the same marketplace name. Setup moves both, and refuses neither as another marketplace.
func TestSyncMovesClaudeCodeToTheNewHubAndBundle(t *testing.T) {
	hub := newFakeHub(t, "tok")
	settings := claudeEnv(t, hub)
	writeSettings(t, settings, `{"extraKnownMarketplaces":{"metro-dev":{"source":{"source":"url","url":"`+marketplaceURL(formerCloudHub)+
		`","headersHelper":"line-lx auth-header"},"autoUpdate":true}},"enabledPlugins":{"metro-lx@metro-dev":true,"basics@metro-dev":true}}`, 0o600)
	cat := &hubCatalog{name: "metro-dev", bundle: bundlePlugin, plugins: []string{"basics"}}
	raw, _, _, err := readClaudeSettings()
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(t.TempDir(), "none")
	// The marketplace at the former address is the cloud hub's own, so not a clash.
	if err := connectSettings(raw, settings, cat, defaultHub, oldDir, "line-lx auth-header"); err != nil {
		t.Fatalf("connectSettings over the former address: %v", err)
	}
	enabled, _ := settingsObject(raw, "enabledPlugins", settings)
	if _, has := enabled["metro-lx@metro-dev"]; has || string(enabled["line-lx@metro-dev"]) != "true" {
		t.Errorf("enabledPlugins after the rename = %v", enabled)
	}
	if !(claudeMarketplaceEntry{Source: "url", URL: marketplaceURL(formerCloudHub)}).ours(defaultHub, oldDir) {
		t.Error("the former address's marketplace isn't the cloud hub's")
	}
	if (claudeMarketplaceEntry{Source: "url", URL: marketplaceURL(formerCloudHub)}).ours(hub.URL, oldDir) {
		t.Error("the former cloud address counts as a self-hosted hub's marketplace")
	}
}

// A hub from before the rename still serves metro-lx: line-lx enables it, and a plugin named line-lx there
// is one like any other.
func TestHubMarketplaceTakesEitherBundle(t *testing.T) {
	serve := func(names ...string) *hubCatalog {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var list []string
			for _, n := range names {
				list = append(list, `{"name":"`+n+`"}`)
			}
			w.Write([]byte(`{"name":"metro-dev","plugins":[` + strings.Join(list, ",") + `]}`))
		}))
		defer srv.Close()
		cat, err := hubMarketplace(&hubClient{hub: srv.URL, token: "tok"})
		if err != nil {
			t.Fatalf("%v: %v", names, err)
		}
		return cat
	}
	if cat := serve("basics", "line-lx"); cat.bundle != "line-lx" || strings.Join(cat.plugins, ",") != "basics" {
		t.Errorf("new hub: %+v", cat)
	}
	if cat := serve("line-lx", "metro-lx", "basics"); cat.bundle != "metro-lx" || strings.Join(cat.plugins, ",") != "line-lx,basics" {
		t.Errorf("hub before the rename: %+v", cat)
	}
}
