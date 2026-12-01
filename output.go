package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	neturl "net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// --- Output for agents and scripts: --json, the error contract and the exit codes. ---
//
// Every command an agent uses takes --json: one JSON document on stdout, the format the guide (guide.md) and the
// README document. A command that fails with --json prints {"error": {"code", "message", "fix", "url"}} on stdout
// instead, and exits non-zero: the hub's own code when it gave one (proposals_off, conflict…), else line-lx's. Without
// --json, the error is one line on stderr, as it always was.

// outSchema is the version of every --json format but status's and usage's, which have their own. A change that can
// break a reader bumps it; a new field doesn't.
const outSchema = 1

// The exit codes. guide.md documents them.
const (
	exitFailed = 1 // it failed: the error says why; doctor found a problem; sync couldn't write an agent
	exitUsage  = 2 // an unknown command, flag or argument
	exitSignIn = 3 // no usable sign-in: the person runs `line-lx login`
	exitPerson = 4 // only a person can do it, in the web app, or the person's role doesn't allow it
)

// jsonOut is every command's --json flag: only the command that runs parses its flags, so they share it.
var jsonOut bool

// jsonWanted says whether the failed command asked for JSON: its --json flag, or --json among the arguments when
// parsing them is what failed.
func jsonWanted(args []string) bool {
	return jsonOut || slices.ContainsFunc(args, func(a string) bool { return a == "--json" || a == "--json=true" })
}

// printJSON writes v on stdout, indented, as the commands' JSON documents are.
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// cliError is a failure as an agent reads it: a stable code, what happened, what to do, and, for what only a person
// can do, the web app's link. say is the line for people, when it isn't the message and the fix.
type cliError struct {
	code, message, fix, url, say string
	exit                         int
}

func (e *cliError) Error() string {
	if e.say != "" {
		return e.say
	}
	if e.fix == "" {
		return e.message
	}
	return strings.TrimSuffix(e.message, ".") + ". " + e.fix
}

// usageError is a command line line-lx can't run: an unknown command, flag or argument.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }

// usageErrorf is a usageError with its own message.
func usageErrorf(format string, a ...any) error { return usageError{fmt.Errorf(format, a...)} }

// webApp is a page of the hub's web app.
func webApp(hub, path string) string { return hub + "/app" + path }

// fixes is what to do about each of the hub's error codes an agent meets, when the hub gave no better.
var fixes = map[string]string{
	"proposals_off":       "This workspace turned proposals off: an admin turns them on in the web app's Settings. The draft stays saved.",
	"drafts_off":          "This workspace turned drafts from agents off: an admin turns them on in the web app's Settings.",
	"draft_limit":         "Delete a draft you don't need (`line-lx draft delete <name>`), then try again.",
	"proposal_pending":    "Wait for the decision, or take the proposal back first: `line-lx withdraw <name>`.",
	"not_proposed":        "Only a proposal that waits for a decision can be taken back: `line-lx proposals --json` says where each stands.",
	"conflict":            "That name is taken: pick another, or update the one that exists.",
	"reserved_name":       "Pick another name: line-lx and metro-lx are reserved.",
	"rate_limited":        "Wait a minute, then try again.",
	"validation_error":    "Fix what the message says, then try again.",
	"invalid_frontmatter": "Give SKILL.md a frontmatter with `name:` (the skill's name) and a `description:` of 1 to 1,024 characters.",
	"unsupported_part":    "Take the hooks, the MCP servers and any shell command that runs on load out of SKILL.md: the hub delivers skills only.",
	"payload_too_large":   "Make the skill smaller: at most 2 MB in all.",
	"not_found":           "Check the name: `line-lx plugins --json` lists the plugins, `line-lx proposals --json` your drafts.",
	"unreviewed_draft":    "It came from a draft and isn't published yet: only people see it, in the web app.",
	"no_workspace":        "The person isn't in a workspace: they ask an admin for an invitation.",
	"forbidden":           "The person's role doesn't allow it: an admin, an owner or the plugin's maintainer can, in the web app.",
	"web_app_only":        "Only a person can do this, in the web app: give them the link.",
}

// errorOf turns any error into the contract's terms. hub is the current hub, for the web app's link ("" when unknown).
func errorOf(err error, hub string) *cliError {
	var ce *cliError
	var usage usageError
	var none errNotSignedIn
	var refused errSignInRefused
	var away errUnreachable
	var ae *apiError
	switch {
	case errors.As(err, &ce):
		return ce
	case errors.As(err, &usage):
		return &cliError{code: "usage", message: clean(err.Error()), fix: "Run `line-lx --help`, or `line-lx guide` for every command.", exit: exitUsage}
	case errors.As(err, &none):
		code := "not_signed_in"
		if none == errMovedSignIn {
			code = "hub_moved"
		}
		return &cliError{code: code, message: none.msg, fix: "Ask the person to run `line-lx login`: they sign in in their browser.", say: none.msg, exit: exitSignIn}
	case errors.As(err, &refused):
		return &cliError{code: "sign_in_refused", message: refused.Error(), fix: "Ask the person to run `line-lx login`: they sign in in their browser.", say: refused.Error(), exit: exitSignIn}
	case errors.As(err, &away):
		return &cliError{code: "unreachable", message: away.Error(), fix: "Check the network, then try again: `line-lx doctor --json` checks the hub.", say: away.Error(), exit: exitFailed}
	case errors.Is(err, errNoAgent):
		return &cliError{code: "no_agent", message: err.Error(), fix: "The person installs Claude Code, Codex or pi, then runs `line-lx sync`.", say: err.Error(), exit: exitFailed}
	case errors.As(err, &ae):
		return hubError(ae, webApp(hub, ""))
	}
	return &cliError{code: "failed", message: clean(err.Error()), fix: "Read the message. `line-lx doctor --json` checks the hub and this machine.", say: err.Error(), exit: exitFailed}
}

// hubError is the hub's refusal in the contract's terms: its code kept, and for what only a person can do (a 403 to a
// token), web_app_only with the web app's link, url.
func hubError(ae *apiError, url string) *cliError {
	code := ae.code
	if code == "" {
		code = map[int]string{http.StatusBadRequest: "bad_request", http.StatusForbidden: "forbidden", http.StatusNotFound: "not_found",
			http.StatusConflict: "conflict", http.StatusTooManyRequests: "rate_limited", http.StatusRequestEntityTooLarge: "payload_too_large"}[ae.status]
	}
	if code == "" {
		code = "hub_error"
	}
	// The hub refuses a token what only a person can do with a 403 that sends them to the web app.
	if ae.status == http.StatusForbidden && (code == "web_app_only" || code == "forbidden" && strings.Contains(strings.ToLower(ae.message), "web app")) {
		code = "web_app_only"
	}
	e := &cliError{code: code, message: clean(ae.message), fix: fixes[code], exit: exitFailed}
	if e.fix == "" {
		e.fix = "Try again later; `line-lx doctor --json` checks the hub."
	}
	// The hub names the page where the person does it: its link wins over line-lx's guess, when it is on the hub.
	if link := strings.TrimRight(hubURL.FindString(ae.message), ".,;)"); link != "" && sameOrigin(link, url) {
		url = link
	}
	switch {
	case code == "web_app_only":
		e.url, e.exit = url, exitPerson
		e.say = "Only a person can do this, in the web app: " + url
		if strings.Contains(e.message, url) {
			e.say = e.message
		}
	case ae.status == http.StatusForbidden:
		e.url, e.exit = url, exitPerson
	}
	if e.say == "" {
		e.say = ae.Error()
	}
	return e
}

// hubURL finds a link in the hub's message.
var hubURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

// sameOrigin is true when a link is on the origin of another: the hub's.
func sameOrigin(link, other string) bool {
	a, errA := neturl.Parse(link)
	b, errB := neturl.Parse(other)
	return errA == nil && errB == nil && a.User == nil && a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host) && a.Host != ""
}

// inWebApp gives a refusal the web app's page where the person does it, in place of the web app's home.
func inWebApp(err error, url string) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.status == http.StatusForbidden {
		return hubError(ae, url)
	}
	return err
}

// fail reports a failed command and returns its exit code: one line on stderr, or with JSON, the error object on
// stdout. A command that already said what failed (errSilent) exits 1 and says nothing more.
func fail(err error, asJSON bool) int {
	if _, ok := err.(errSilent); ok {
		return exitFailed
	}
	hub, _ := currentHub()
	e := errorOf(err, hub)
	if asJSON {
		body := object{{"code", e.code}, {"message", e.message}, {"fix", e.fix}}
		if e.url != "" {
			body = append(body, field{"url", e.url})
		}
		_ = printJSON(object{{"error", body}})
	} else {
		fmt.Fprintln(os.Stderr, e.Error())
	}
	return e.exit
}

// field is one member of a JSON object, and object one whose members keep their order: schema and hub first.
type field struct {
	key   string
	value any
}

type object []field

func (o object) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(f.key)
		b.Write(key)
		b.WriteByte(':')
		var value strings.Builder
		enc := json.NewEncoder(&value)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(f.value); err != nil {
			return nil, err
		}
		b.WriteString(strings.TrimSuffix(value.String(), "\n"))
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// doc is a command's JSON document: its schema, the hub, then its own members.
func doc(hub string, fields object) object {
	return append(object{{"schema", outSchema}, {"hub", hub}}, fields...)
}
