package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/zalando/go-keyring"
)

// The cloud hub. Not the landing's domain, line-lx.com: it only sends the hub's paths here.
const defaultHub = "https://app.line-lx.com"

// formerCloudHub is the cloud hub's address before line-lx 0.4.4. It no longer serves the API, and its
// sign-ins can't be used at the new address, whose tokens name another issuer and audience. Kept only to move
// a machine that still names it.
const formerCloudHub = "https://metro-lx-moqastudio-e1425ede.koyeb.app"

// errHubMoved: a hub URL is the cloud hub's former address. errHubMovedEnv: LINE_LX_HUB is.
var (
	errHubMoved    = fmt.Errorf("The hub moved to %s: use that address, or leave --hub out.", defaultHub)
	errHubMovedEnv = fmt.Errorf("The hub moved to %s. Set LINE_LX_HUB=%s.", defaultHub, defaultHub)
)

// errMovedSignIn: this machine was signed in to the cloud hub's former address, and not yet to the new one.
var errMovedSignIn = errNotSignedIn{fmt.Sprintf("The hub moved to %s. Run `line-lx login` to sign in there.", defaultHub), "the hub moved"}

// The keychain holds one entry per hub (account = hub URL), so a cloud and a self-hosted hub coexist.
const keychainService = "line-lx"

// errNotSignedIn: the keychain has no usable sign-in for the hub, so `line-lx login` is the fix. why says what's
// wrong with it in a few words, for doctor's row and notice.
type errNotSignedIn struct{ msg, why string }

func (e errNotSignedIn) Error() string { return e.msg }

var errExpired = errNotSignedIn{"Your session expired. Run `line-lx login`.", "expired"}

type creds struct {
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	Resource     string    `json:"resource"` // the tokens' audience; earlier versions didn't store it
}

// --- Config: the current hub ---

func configPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "line-lx", "config.json"), nil
}

// checkHub accepts https URLs, and http only on this machine, with an optional path prefix.
// It returns the URL without a trailing slash: the form used as the keychain account and in stamps.
// The cloud hub's former address is refused with errHubMoved.
func checkHub(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !allowedScheme(u) {
		return "", fmt.Errorf("%q isn't a valid hub URL: use https://host[/path], or http only for localhost.", clean(raw))
	}
	hub := strings.TrimRight(u.Scheme+"://"+strings.ToLower(u.Host)+u.EscapedPath(), "/")
	if hub == formerCloudHub {
		return "", errHubMoved
	}
	return hub, nil
}

func allowedScheme(u *url.URL) bool {
	host := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

// currentHub picks the hub: LINE_LX_HUB, else the one saved by `line-lx login --hub`, else the cloud hub.
// The cloud hub's former address, saved by every login before 0.4.4, is the cloud hub: its sign-in can't be
// used there, so loadCreds says to sign in again. Set by hand in LINE_LX_HUB, it is refused: change it.
func currentHub() (string, error) {
	if env := os.Getenv("LINE_LX_HUB"); env != "" {
		hub, err := checkHub(env)
		if errors.Is(err, errHubMoved) {
			return "", errHubMovedEnv
		}
		return hub, err
	}
	if saved := savedHub(); saved != "" {
		hub, err := checkHub(saved)
		if errors.Is(err, errHubMoved) {
			return defaultHub, nil
		}
		return hub, err
	}
	return defaultHub, nil
}

// savedHub is the hub in line-lx's config, as written there; "" without one.
func savedHub() string {
	path, err := configPath()
	if err != nil {
		return ""
	}
	var cfg struct{ Hub string }
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &cfg) == nil {
		return cfg.Hub
	}
	return ""
}

// hubMovedHere is true when hub is the cloud hub, and this machine's config still names its former address:
// the person signed in there, never at the new one.
func hubMovedHere(hub string) bool {
	_, err := checkHub(savedHub())
	return hub == defaultHub && errors.Is(err, errHubMoved)
}

func saveHub(hub string) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(map[string]string{"hub": hub})
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// --- Keychain (credstore.go: or a private file, on a machine without one) ---

func loadCreds(hub string) (*creds, error) {
	raw, err := credGet(hub)
	if errors.Is(err, keyring.ErrNotFound) && hubMovedHere(hub) {
		return nil, errMovedSignIn
	}
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, errNotSignedIn{fmt.Sprintf("Not signed in to %s. Run `line-lx login`.", hub), "not signed in"}
	}
	if err != nil {
		return nil, err
	}
	var c creds
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil, errNotSignedIn{fmt.Sprintf("The stored sign-in for %s is unreadable. Run `line-lx login`.", hub), "unreadable"}
	}
	return &c, nil
}

func saveCreds(hub string, c *creds) error {
	data, _ := json.Marshal(c)
	return credSet(hub, string(data))
}

// --- Tokens ---

// needsRefresh is true when the token expires within a minute: refresh before a request can fail mid-way.
func needsRefresh(c *creds, now time.Time) bool {
	return now.Add(60 * time.Second).After(c.ExpiresAt)
}

// keychainToken returns a valid access token for the hub from the keychain, refreshing it when needed.
// With a still-valid token it makes no network call.
func keychainToken(hub string) (string, error) {
	c, err := loadCreds(hub)
	if err != nil {
		return "", err
	}
	// Earlier versions signed in for the hub's MCP server, whose tokens the API refuses.
	if c.Resource != apiResource(hub) {
		return "", errNotSignedIn{fmt.Sprintf("Your sign-in to %s is from an earlier line-lx. Run `line-lx login`.", hub), "from an earlier line-lx"}
	}
	if !needsRefresh(c, time.Now()) {
		return c.AccessToken, nil
	}
	if c.RefreshToken == "" {
		return "", errExpired
	}
	// No lock: parallel line-lx commands near expiry each refresh. The hub's OAuth provider accepts a
	// reused refresh token for 30 s, so they all get valid tokens.
	oauth, err := discover(hub)
	if err != nil {
		return "", err
	}
	fresh, err := requestToken(oauth.TokenEndpoint, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.RefreshToken},
		"client_id":     {c.ClientID},
		"resource":      {c.Resource},
	})
	// The hub refusing the refresh (any 4xx but a rate limit: invalid_grant, or invalid_client for a
	// client it no longer has) means signing in again; a network or server error is just reported.
	var oe *oauthError
	if errors.As(err, &oe) && oe.status >= 400 && oe.status < 500 && oe.status != http.StatusTooManyRequests {
		return "", errExpired
	}
	if err != nil {
		return "", fmt.Errorf("Can't refresh the sign-in: %v", err)
	}
	fresh.ClientID, fresh.Resource = c.ClientID, c.Resource
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = c.RefreshToken
	}
	if err := saveCreds(hub, fresh); err != nil {
		return "", err
	}
	return fresh.AccessToken, nil
}

// bearer is the token every command uses: LINE_LX_TOKEN (CI) wins over the keychain, but only for the
// hub LINE_LX_HUB names, so the token never goes to another hub (`line-lx setup --hub`).
func bearer(hub string) (string, error) {
	if t := os.Getenv("LINE_LX_TOKEN"); t != "" {
		if os.Getenv("LINE_LX_HUB") == "" {
			return "", errors.New("LINE_LX_TOKEN needs LINE_LX_HUB, so the token only goes to the hub it belongs to.")
		}
		if own, err := checkHub(os.Getenv("LINE_LX_HUB")); err != nil || own != hub {
			return "", fmt.Errorf("LINE_LX_TOKEN belongs to LINE_LX_HUB, not to %s.", hub)
		}
		return t, nil
	}
	return keychainToken(hub)
}

// errNeedsRefresh: the stored sign-in is usable, but its access token must be refreshed first.
var errNeedsRefresh = errors.New("the sign-in needs a refresh")

// storedToken is bearer without the network: LINE_LX_TOKEN, or the keychain's access token while it is valid,
// with the stored sign-in's expiry. errNeedsRefresh when it must be refreshed; keychainToken's errors otherwise.
// It never refreshes: a refresh rotates the refresh token at the hub, and a caller with a deadline (`notice`)
// must never risk stopping one half-way, which would leave this machine holding a revoked refresh token.
func storedToken(hub string) (token string, expiresAt time.Time, err error) {
	if os.Getenv("LINE_LX_TOKEN") != "" {
		token, err = bearer(hub)
		return token, time.Time{}, err
	}
	c, err := loadCreds(hub)
	if err != nil {
		return "", time.Time{}, err
	}
	if c.Resource != apiResource(hub) {
		return "", time.Time{}, errNotSignedIn{fmt.Sprintf("Your sign-in to %s is from an earlier line-lx. Run `line-lx login`.", hub), "from an earlier line-lx"}
	}
	switch {
	case !needsRefresh(c, time.Now()):
		return c.AccessToken, c.ExpiresAt, nil
	case c.RefreshToken == "":
		return "", c.ExpiresAt, errExpired
	}
	return "", c.ExpiresAt, errNeedsRefresh
}

// authHeaderWait is how long auth-header waits for the hub: under the 10 s Claude Code gives it.
const authHeaderWait = 9 * time.Second

// runAuthHeader is what Claude Code runs to sign in to the hub: the headersHelper of the hub's marketplace.
// It prints the person's token as one JSON object of HTTP headers and nothing else on stdout. Claude Code
// waits at most 10 s for it, and reuses its output for 60 s, which a token refreshed in its last minute covers.
func runAuthHeader() error {
	hub, err := currentHub()
	if err != nil {
		return err
	}
	// Claude Code says which marketplace or archive it asks headers for, and the token only goes to its own
	// hub. Without either, it isn't Claude Code asking: line-lx refuses.
	market, archive := os.Getenv("CLAUDE_CODE_MARKETPLACE_URL"), os.Getenv("CLAUDE_CODE_PLUGIN_ARCHIVE_URL")
	if market == "" && archive == "" {
		return errors.New("line-lx auth-header is only for Claude Code, which runs it to sign in to the hub's marketplace.")
	}
	for _, raw := range []string{market, archive} {
		if raw != "" && hub == defaultHub && onHub(raw, formerCloudHub) {
			return fmt.Errorf("Claude Code asks for the hub's former address. The hub moved to %s: run `line-lx setup`.", defaultHub)
		}
		if raw != "" && !onHub(raw, hub) {
			return fmt.Errorf("%s isn't on %s, so line-lx won't give it your sign-in.", clean(raw), hub)
		}
	}
	// A refresh can take longer than Claude Code waits: line-lx stops first, and says why.
	stop := time.AfterFunc(authHeaderWait, func() {
		fmt.Fprintf(os.Stderr, "The hub at %s didn't answer within %s, so line-lx stopped.\n", hub, authHeaderWait)
		os.Exit(1)
	})
	defer stop.Stop()
	token, err := bearer(hub)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(map[string]string{"Authorization": "Bearer " + token})
	fmt.Println(string(data))
	return nil
}

// onHub is true when raw is on the hub: its scheme, host and port, and under its path.
func onHub(raw, hub string) bool {
	u, err := url.Parse(raw)
	h, _ := url.Parse(hub)
	return err == nil && u.User == nil && u.Scheme == h.Scheme && strings.EqualFold(u.Host, h.Host) &&
		strings.HasPrefix(u.EscapedPath(), h.EscapedPath()+"/") && !slices.Contains(strings.Split(u.Path, "/"), "..")
}

// --- OAuth (the hub is the provider) ---

type oauthConfig struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RegistrationEndpoint  string `json:"registration_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
	// Where line-lx asks for a code to sign in with (RFC 8628); "" on a hub that can't.
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
}

// apiResource is the hub's API, the resource (RFC 8707) line-lx asks tokens for: the API refuses tokens
// issued for anything else, such as the hub's MCP server.
func apiResource(hub string) string { return hub + "/api" }

// discover reads the hub's OAuth metadata. The authorization endpoint is opened in the browser, so every
// endpoint must be on the hub itself: a hub can't send line-lx (or the browser opener) anywhere else.
func discover(hub string) (*oauthConfig, error) {
	var oc oauthConfig
	if err := getJSON(hub+"/.well-known/oauth-authorization-server", &oc); err != nil {
		return nil, err
	}
	onHub := func(endpoint string) bool { return hubsOwn(hub, endpoint) }
	ok := strings.TrimRight(oc.Issuer, "/") == hub &&
		onHub(oc.AuthorizationEndpoint) && onHub(oc.TokenEndpoint) && onHub(oc.RegistrationEndpoint) &&
		(oc.RevocationEndpoint == "" || onHub(oc.RevocationEndpoint)) &&
		(oc.DeviceAuthorizationEndpoint == "" || onHub(oc.DeviceAuthorizationEndpoint))
	if !ok {
		return nil, fmt.Errorf("The hub at %s announces OAuth endpoints that aren't its own, so line-lx won't use them.", hub)
	}
	return &oc, nil
}

// hubsOwn is true when endpoint is on the hub's origin: its host and port, over https (http only on this machine).
func hubsOwn(hub, endpoint string) bool {
	h, _ := url.Parse(hub)
	u, err := url.Parse(endpoint)
	return err == nil && allowedScheme(u) && u.Host == h.Host && u.User == nil
}

func getJSON(u string, out any) error {
	res, err := httpClient.Get(u)
	if err != nil {
		return fmt.Errorf("Can't reach %s: %v", u, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		// The hub's own words when it gives some, as for the API (a hub that moved says where).
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e) == nil && strings.TrimSpace(e.Error.Message) != "" {
			return fmt.Errorf("%s answered %d: %s", u, res.StatusCode, bounded(clean(e.Error.Message), 300))
		}
		return fmt.Errorf("%s answered %d.", u, res.StatusCode)
	}
	if err := json.NewDecoder(limited(res.Body)).Decode(out); err != nil {
		return fmt.Errorf("%s isn't valid JSON: %v", u, err)
	}
	return nil
}

// oauthError is the token endpoint's refusal; its code tells an expired sign-in from other failures.
type oauthError struct {
	status            int
	code, description string
}

func (e *oauthError) Error() string {
	return clean(strings.TrimSpace(fmt.Sprintf("the hub refused the token request (%d %s %s)", e.status, e.code, e.description)))
}

func requestToken(endpoint string, form url.Values) (*creds, error) {
	res, err := httpClient.PostForm(endpoint, form)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var body struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	_ = json.NewDecoder(limited(res.Body)).Decode(&body)
	if res.StatusCode != http.StatusOK || body.AccessToken == "" {
		return nil, &oauthError{res.StatusCode, body.Error, body.Description}
	}
	// A missing lifetime gets 5 minutes; an absurd one is capped at 30 days.
	expiresIn := time.Duration(body.ExpiresIn) * time.Second
	if body.ExpiresIn <= 0 {
		expiresIn = 5 * time.Minute
	}
	expiresIn = min(expiresIn, 30*24*time.Hour)
	return &creds{
		AccessToken:  body.AccessToken,
		RefreshToken: body.RefreshToken,
		ExpiresAt:    time.Now().Add(expiresIn),
	}, nil
}

func randomString() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

type callbackResult struct{ code, err string }

// callbackHandler answers the browser's redirect after sign-in. A request without this login's state is
// refused and ignored, so a stray or forged request can't end the login.
func callbackHandler(state string, done chan<- callbackResult) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/callback" || q.Get("state") != state {
			http.Error(w, "This isn't the sign-in line-lx is waiting for.", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		res := callbackResult{code: q.Get("code")}
		switch {
		case q.Get("error") != "":
			res = callbackResult{err: clean(strings.TrimSpace(q.Get("error") + " " + q.Get("error_description")))}
		case res.code == "":
			res = callbackResult{err: "the hub sent no authorization code"}
		}
		if res.err != "" {
			fmt.Fprintln(w, "Sign-in failed. You can close this tab.")
		} else {
			fmt.Fprintln(w, "Signed in to line-lx. You can close this tab.")
		}
		select {
		case done <- res:
		default:
		}
	})
}

// flagOrCurrentHub is the hub a `--hub` flag names, else the current one.
func flagOrCurrentHub(hubFlag string) (string, error) {
	if hubFlag != "" {
		return checkHub(hubFlag)
	}
	return currentHub()
}

func runLogin(hubFlag string, withCode bool) error {
	hub, err := flagOrCurrentHub(hubFlag)
	if err != nil {
		return err
	}
	writeHeader(os.Stdout, colorDepth(os.Stdout), []seg{plain("login")}, nil)
	fmt.Println()
	_, err = login(hub, withCode)
	return err
}

// login signs in to the hub and returns who signed in: with a code (device.go) when asked to or when the browser runs on
// another machine, if the hub can; else through this machine's browser. It never reads stdin, so it works without
// a terminal.
func login(hub string, withCode bool) (*me, error) {
	oauth, err := discover(hub)
	if err != nil {
		return nil, err
	}
	p := colorDepth(os.Stdout)
	var c *creds
	if (withCode || remoteSession()) && oauth.DeviceAuthorizationEndpoint != "" {
		c, err = codeSignIn(hub, oauth, p)
	} else {
		if withCode {
			printLines(paragraph(2, seg{"The hub at " + hostOf(hub) + " can't sign in with a code, so line-lx signs in through the browser.", p.dim}))
		}
		c, err = browserSignIn(hub, oauth, p)
	}
	if err != nil {
		return nil, err
	}
	return keepSignIn(hub, oauth, c, p)
}

// browserSignIn: OAuth 2.1 authorization code + PKCE, with a fresh client registered for a loopback callback.
// The person signs in in the browser.
func browserSignIn(hub string, oauth *oauthConfig, p painter) (*creds, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("Can't open a local port for the sign-in callback: %v", err)
	}
	defer listener.Close()
	// The loopback IP, not "localhost", as RFC 8252 recommends: it can't resolve elsewhere.
	port := listener.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	clientID, err := registerClient(oauth.RegistrationEndpoint, map[string]any{
		"client_name":   "line-lx CLI",
		"redirect_uris": []string{redirectURI},
		"grant_types":   []string{"authorization_code", "refresh_token"},
	})
	if err != nil {
		return nil, err
	}

	verifier, state := randomString(), randomString()
	challenge := sha256.Sum256([]byte(verifier))
	authURL := oauth.AuthorizationEndpoint + "?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {"openid profile email offline_access"},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"resource":              {apiResource(hub)},
	}.Encode()

	done := make(chan callbackResult, 1)
	server := &http.Server{Handler: callbackHandler(state, done), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())

	// The URL on a line of its own, whole, so it can be copied.
	fmt.Printf("  Opening your browser to sign in. If it doesn't open, visit:\n  %s\n", authURL)
	if remoteSession() {
		// Only with a hub that can't sign in with a code. The hub sends the browser back to 127.0.0.1 on this machine,
		// which a browser elsewhere can't reach.
		for _, line := range paragraph(2, seg{fmt.Sprintf("On a remote machine, the browser must reach this machine's port %d: on your computer, run", port), p.dim}) {
			fmt.Println(line)
		}
		fmt.Printf("    ssh -N -L %d:127.0.0.1:%d <this machine>\n", port, port)
		fmt.Println("  " + p.dim("then open the URL above there."))
	}
	openBrowser(authURL)

	var res callbackResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Minute):
		return nil, errors.New("Sign-in timed out after 5 minutes. Run `line-lx login` again.")
	}
	if res.err != "" {
		return nil, fmt.Errorf("Sign-in failed: %s.", res.err)
	}

	c, err := requestToken(oauth.TokenEndpoint, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {res.code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {apiResource(hub)},
	})
	if err != nil {
		return nil, fmt.Errorf("Sign-in failed: %v.", err)
	}
	c.ClientID = clientID
	return c, nil
}

// keepSignIn keeps a sign-in that worked, whichever way it was made: the hub in the config, the tokens in the keychain,
// and the sign-in it replaces revoked. It returns who signed in.
func keepSignIn(hub string, oauth *oauthConfig, c *creds, p painter) (*me, error) {
	c.Resource = apiResource(hub)
	// The sign-in this one replaces, if any: revoked once the new one is saved.
	previous, _ := loadCreds(hub)
	// The hub first: a failed config write must not leave a sign-in the next commands can't find.
	if err := saveHub(hub); err != nil {
		return nil, fmt.Errorf("Can't save the hub in the config: %v", err)
	}
	if err := saveCreds(hub, c); err != nil {
		return nil, err
	}
	revoke(oauth, previous)
	if hub == defaultHub {
		// The sign-in to the cloud hub's former address, if this machine still has one: no hub takes it any
		// more, and the former address revokes nothing. Best effort.
		_ = credDelete(formerCloudHub)
	}

	// Use the fresh token, not LINE_LX_TOKEN, to confirm who just signed in.
	api := &hubClient{hub: hub, token: c.AccessToken}
	var m me
	if err := api.do("GET", "/api/me", nil, &m); err != nil {
		return nil, err
	}
	fmt.Println()
	printLines(signInRow(&m, hub, p))
	return &m, nil
}

// signInRow is a sign-in that worked, for people: who, in which workspace, on which hub.
func signInRow(m *me, hub string, c painter) []string {
	return checkRow(c, checkOK, "Sign-in", plain(clean(m.User.Name)), seg{" " + clean(m.User.Email), c.dim},
		plain(" · "+clean(m.Org.Name)), seg{" · " + hostOf(hub), c.dim})
}

// remoteSession guesses that the browser runs on another machine: line-lx runs over SSH, or on Linux
// without a display. login then signs in with a code.
func remoteSession() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	return runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
}

// registerClient registers a public client for one sign-in (RFC 7591), described by meta, and returns its id.
func registerClient(endpoint string, meta map[string]any) (string, error) {
	meta["token_endpoint_auth_method"] = "none"
	body, _ := json.Marshal(meta)
	res, err := httpClient.Post(endpoint, "application/json", strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("Can't reach the hub: %v", err)
	}
	defer res.Body.Close()
	var out struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(limited(res.Body)).Decode(&out)
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK || out.ClientID == "" {
		return "", fmt.Errorf("The hub refused to register the CLI (%d).", res.StatusCode)
	}
	return out.ClientID, nil
}

// openBrowser is a variable so tests can play the browser.
var openBrowser = func(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start() // The URL is printed too, so a missing opener is fine.
}

func runLogout() error {
	hub, err := currentHub()
	if err != nil {
		return err
	}
	p := colorDepth(os.Stdout)
	writeHeader(os.Stdout, p, []seg{plain("logout")}, nil)
	fmt.Println()
	// Forget the sign-in first, so being offline never keeps it; then revoke what's in memory.
	c, _ := loadCreds(hub)
	// The cloud hub's former address: its sign-in goes, with nothing to revoke there (it answers 410), and the config
	// that still names it now names the hub, so no command says the hub moved anymore.
	movedOut := false
	if hub == defaultHub {
		movedOut = credDelete(formerCloudHub) == nil
		if hubMovedHere(hub) {
			if err := saveHub(defaultHub); err != nil {
				return err
			}
		}
	}
	if movedOut {
		fmt.Println(new(row).at(2, p.mark(checkOK)).at(5, plain("Signed out of the hub's former address, "+hostOf(formerCloudHub)+".")).String())
	}
	err = credDelete(hub)
	if errors.Is(err, keyring.ErrNotFound) {
		if !movedOut {
			fmt.Println(new(row).at(2, p.mark(checkNone)).at(5, plain("Not signed in to "+hostOf(hub)+".")).String())
		}
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Println(new(row).at(2, p.mark(checkOK)).at(5, plain("Signed out of "+hostOf(hub)+".")).String())
	if c != nil && c.RefreshToken != "" {
		if oauth, err := discover(hub); err == nil {
			revoke(oauth, c)
		}
	}
	return nil
}

// revoke revokes a sign-in's refresh token at the hub, so a copy of its keychain entry is useless. Best
// effort: a failure changes nothing.
func revoke(oauth *oauthConfig, c *creds) {
	if c == nil || c.RefreshToken == "" || oauth.RevocationEndpoint == "" {
		return
	}
	form := url.Values{"token": {c.RefreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {c.ClientID}}
	if res, err := httpClient.PostForm(oauth.RevocationEndpoint, form); err == nil {
		res.Body.Close()
	}
}
