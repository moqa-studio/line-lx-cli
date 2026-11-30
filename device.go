package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// --- Sign-in with a code (RFC 8628): for a machine whose browser is elsewhere, such as one reached over SSH. ---
//
// line-lx shows a short code and the hub's /device page; the person opens the page on any device, signed in there,
// enters the code and approves. line-lx asks the hub every few seconds until they do. The hub never gives a link with
// the code in it, and line-lx never makes one: a link someone else sent must not be enough to approve.

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// deviceWait waits between two asks to the hub. A variable so tests don't wait.
var deviceWait = time.Sleep

var errCodeDenied = errors.New("Sign-in was denied on the approval page. If you didn't deny it, a workspace of yours " +
	"may not allow signing in with a code: the page says which.")

// errCodeExpired: the code ran out before the person approved it.
func errCodeExpired(life time.Duration) error {
	return fmt.Errorf("The code expired after %s. Run `line-lx login` again.", minutes(life))
}

// deviceCode is the hub's answer to a request for a code.
type deviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int64  `json:"expires_in"`
	Interval        int64  `json:"interval"`
	Error           string `json:"error"`
	Description     string `json:"error_description"`
}

// codeSignIn signs in with a code: a fresh client for this machine, a code from the hub, then the hub's tokens once
// the person approved it.
func codeSignIn(hub string, oauth *oauthConfig, p painter) (*creds, error) {
	clientID, err := registerClient(oauth.RegistrationEndpoint, map[string]any{
		"client_name":      deviceClientName(),
		"grant_types":      []string{deviceGrant, "refresh_token"},
		"application_type": "native",
	})
	if err != nil {
		return nil, err
	}
	dc, err := askCode(hub, oauth.DeviceAuthorizationEndpoint, clientID)
	if err != nil {
		return nil, err
	}
	// A missing lifetime or interval gets RFC 8628's defaults; absurd ones are capped.
	life := time.Duration(dc.ExpiresIn) * time.Second
	if dc.ExpiresIn <= 0 {
		life = 10 * time.Minute
	}
	life = min(life, 30*time.Minute)
	interval := time.Duration(dc.Interval) * time.Second
	if dc.Interval <= 0 {
		interval = 5 * time.Second
	}
	interval = min(interval, time.Minute)

	printLines(paragraph(2, plain("Sign in to "+hostOf(hub)+" with a code.")))
	fmt.Println()
	// The page's URL on its line, whole, so it can be copied; the code at the same column.
	fmt.Println(new(row).at(2, plain("On any device, open")).at(24, plain(clean(dc.VerificationURI))).String())
	fmt.Println(new(row).at(2, plain("and enter")).at(24, seg{userCodeText(dc.UserCode), p.bold}).String())
	fmt.Println()
	printLines(paragraph(2, seg{"Enter it only if you started this sign-in yourself. It expires in " + minutes(life) + ".", p.dim}))
	const waiting = "Waiting for you to approve"
	s := spin(os.Stdout, p, p != noColor, waiting)
	if p == noColor {
		fmt.Println("  " + waiting + "…")
	}
	c, err := awaitApproval(oauth.TokenEndpoint, clientID, dc.DeviceCode, life, interval)
	s.stop()
	return c, err
}

// askCode asks the hub for a code, for the hub's API, and checks the hub's answer: the page to enter it on must be the
// hub's own.
func askCode(hub, endpoint, clientID string) (*deviceCode, error) {
	res, err := httpClient.PostForm(endpoint, url.Values{
		"client_id": {clientID},
		"scope":     {"openid profile email offline_access"},
		"resource":  {apiResource(hub)},
	})
	if err != nil {
		return nil, fmt.Errorf("Can't reach the hub: %v", err)
	}
	defer res.Body.Close()
	var dc deviceCode
	_ = json.NewDecoder(limited(res.Body)).Decode(&dc)
	if res.StatusCode != http.StatusOK {
		why := bounded(clean(strings.TrimSpace(fmt.Sprintf("%d %s %s", res.StatusCode, dc.Error, dc.Description))), 300)
		return nil, fmt.Errorf("The hub refused to give a code to sign in with (%s).", why)
	}
	dc.UserCode = strings.ReplaceAll(dc.UserCode, "-", "")
	if dc.DeviceCode == "" || !validUserCode(dc.UserCode) {
		return nil, fmt.Errorf("The hub at %s answered without a usable code to sign in with.", hub)
	}
	if !hubsOwn(hub, dc.VerificationURI) {
		return nil, fmt.Errorf("The hub at %s asks you to enter the code on a page that isn't its own, so line-lx won't show it.", hub)
	}
	return &dc, nil
}

// awaitApproval asks the hub for the tokens every interval until the person approves the code, denies it, or the
// code expires.
func awaitApproval(endpoint, clientID, deviceCode string, life, interval time.Duration) (*creds, error) {
	deadline := time.Now().Add(life)
	form := url.Values{"grant_type": {deviceGrant}, "device_code": {deviceCode}, "client_id": {clientID}}
	failures := 0
	for {
		deviceWait(interval)
		if time.Now().After(deadline) {
			return nil, errCodeExpired(life)
		}
		c, err := requestToken(endpoint, form)
		if err == nil {
			c.ClientID = clientID
			return c, nil
		}
		var oe *oauthError
		if !errors.As(err, &oe) || oe.status >= 500 || oe.status == http.StatusTooManyRequests {
			// The network or the hub failing for a moment: keep waiting, more slowly, but not forever.
			if failures++; failures == 3 {
				return nil, fmt.Errorf("Sign-in failed: %v.", err)
			}
			interval += 5 * time.Second
			continue
		}
		failures = 0
		switch oe.code {
		case "authorization_pending":
		case "slow_down":
			// RFC 8628 §3.5: 5 seconds more, from now on.
			interval += 5 * time.Second
		case "access_denied":
			return nil, errCodeDenied
		case "expired_token":
			return nil, errCodeExpired(life)
		default:
			return nil, fmt.Errorf("Sign-in failed: %v.", err)
		}
	}
}

// validUserCode is true for a code made of capital letters and digits, of a length people type: what the hub
// gives, and nothing that could change the terminal.
func validUserCode(code string) bool {
	if len(code) < 4 || len(code) > 16 {
		return false
	}
	for _, r := range code {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// userCodeText is the code as people read it: WDJB-MJHT.
func userCodeText(code string) string {
	if len(code)%2 == 0 && len(code) >= 8 {
		return code[:len(code)/2] + "-" + code[len(code)/2:]
	}
	return code
}

// deviceClientName names the client of a sign-in with a code after this machine, which the approval page shows:
// "line-lx on mac-mini". The short hostname keeps only letters, digits and dashes, 40 at most.
func deviceClientName() string {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	var b strings.Builder
	for _, r := range host {
		if b.Len() == 40 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "line-lx"
	}
	return "line-lx on " + b.String()
}

// minutes is d in whole minutes, for people: "10 minutes", "1 minute".
func minutes(d time.Duration) string {
	n := max(1, int((d+time.Minute-1)/time.Minute))
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}
