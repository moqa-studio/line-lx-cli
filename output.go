package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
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

// cliError is a failure as an agent reads it: a stable code, what happened, what to do, for what only a person can do
// the web app's link, and for a rate limit, the seconds to wait.
type cliError struct {
	code, message, fix, url string
	retryAfter              int
	exit                    int
}

func (e *cliError) Error() string {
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

// fixes is what to do about each error code, when nothing better is known. Each reads right for the person and for
// their agent: the guide tells the agent which ones are the person's to do.
var fixes = map[string]string{
	"usage":               "Run `line-lx --help`, or `line-lx guide` for every command.",
	"not_signed_in":       "Run `line-lx login`: it signs in in the browser.",
	"hub_moved":           "Run `line-lx login`: it signs in in the browser.",
	"sign_in_refused":     "Run `line-lx login`: it signs in in the browser.",
	"unreachable":         "Check the network, then try again: `line-lx doctor` checks the hub.",
	"no_agent":            "Install Claude Code, Codex or pi, then run `line-lx sync`.",
	"failed":              "`line-lx doctor` checks the hub and this machine.",
	"proposals_off":       "An admin turns proposals on in the web app's Settings. The draft stays saved.",
	"drafts_off":          "An admin turns drafts from agents on in the web app's Settings.",
	"draft_limit":         "Delete a draft you don't need (`line-lx draft delete <name>`), then try again.",
	"proposal_pending":    "Wait for the decision, or take the proposal back first: `line-lx withdraw <name>`.",
	"not_proposed":        "Only a proposal that waits for a decision can be taken back: `line-lx proposals` says where each stands.",
	"conflict":            "That name is taken: pick another, or update the one that exists.",
	"reserved_name":       "Pick another name: line-lx and metro-lx are reserved.",
	"validation_error":    "Fix what the message says, then try again.",
	"invalid_frontmatter": "Give SKILL.md a frontmatter with `name:` (the skill's name) and a `description:` of 1 to 1,024 characters.",
	"unsupported_part":    "Take the hooks, the MCP servers and any shell command that runs on load out of SKILL.md: the hub delivers skills only.",
	"payload_too_large":   "Make the skill smaller: at most 2 MB in all.",
	"not_found":           "Check the name: `line-lx plugins` lists the plugins, `line-lx proposals` the drafts.",
	"unreviewed_draft":    "It came from a draft and isn't published yet: only people see it, in the web app.",
	"no_workspace":        "Ask an admin for an invitation to a workspace.",
	"forbidden":           "The role doesn't allow it: an admin, an owner or the plugin's maintainer can, in the web app.",
	"web_app_only":        "Only a person can do this, in the web app: open the link.",
}

// exits are the exit codes of the codes that don't exit 1: the guide's table lists them all.
var exits = map[string]int{
	"usage": exitUsage, "invalid_name": exitUsage, "invalid_description": exitUsage, "reserved_name": exitUsage,
	"not_signed_in": exitSignIn, "hub_moved": exitSignIn, "sign_in_refused": exitSignIn,
	"web_app_only": exitPerson, "forbidden": exitPerson, "proposals_off": exitPerson, "drafts_off": exitPerson, "no_workspace": exitPerson,
}

// failure is an error of line-lx's own code, with its fix and exit code.
func failure(code, message string) *cliError {
	return &cliError{code: code, message: message, fix: fixes[code], exit: exitOf(code)}
}

func exitOf(code string) int {
	if exit, ok := exits[code]; ok {
		return exit
	}
	return exitFailed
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
		return failure("usage", clean(err.Error()))
	case errors.As(err, &none) && none == errMovedSignIn:
		return failure("hub_moved", none.msg)
	case errors.As(err, &none):
		return failure("not_signed_in", none.msg)
	case errors.As(err, &refused):
		return failure("sign_in_refused", refused.Error())
	case errors.As(err, &away):
		return failure("unreachable", away.Error())
	case errors.Is(err, errNoAgent):
		return failure("no_agent", err.Error())
	case errors.As(err, &ae):
		return hubError(ae, hub, webApp(hub, ""))
	}
	return failure("failed", clean(err.Error()))
}

// hubError is the hub's refusal in the contract's terms: its code kept, and for what only a person can do (a 403 to a
// token), web_app_only with the web app's link, url.
func hubError(ae *apiError, hub, url string) *cliError {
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
	e := failure(code, clean(ae.message))
	if e.fix == "" {
		e.fix = "Try again later: `line-lx doctor` checks the hub."
	}
	if code == "rate_limited" {
		e.retryAfter = ae.retryAfter
		if e.retryAfter == 0 {
			e.retryAfter = waitIn(e.message)
		}
		e.fix = "Wait " + waitText(e.retryAfter) + " before you try again, and don't retry sooner: the hub counts every try."
	}
	// The hub names the page where the person does it: its link wins over line-lx's guess, when it is on the hub.
	// Taken from the cleaned message, so it holds no escape sequence or bidi override.
	if link := strings.TrimRight(hubURL.FindString(e.message), ".,;)"); link != "" && hub != "" && onHub(link, hub) {
		url = link
	}
	switch {
	case code == "proposals_off" || code == "drafts_off":
		e.url = webApp(hub, "/settings") // where an admin turns them on
	case ae.status == http.StatusForbidden:
		e.url, e.exit = url, exitPerson
	}
	return e
}

// waitIn reads a wait in the hub's message, such as "retry in 58 min", in seconds; 0 when it says none.
func waitIn(message string) int {
	m := waitPhrase.FindStringSubmatch(message)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	switch unit := strings.ToLower(m[2]); {
	case strings.HasPrefix(unit, "h"):
		return n * 3600
	case strings.HasPrefix(unit, "m"):
		return n * 60
	}
	return n
}

var waitPhrase = regexp.MustCompile(`(?i)\b(\d{1,6})\s*(hours?|h|minutes?|mins?|m|seconds?|secs?|s)\b`)

// waitText is a wait for people: "58 minutes", "30 seconds", or "a while" when unknown.
func waitText(seconds int) string {
	switch {
	case seconds <= 0:
		return "a while (at least an hour for an hourly limit)"
	case seconds < 120:
		return plural(seconds, "second")
	case seconds < 2*3600:
		return plural((seconds+59)/60, "minute")
	}
	return plural((seconds+3599)/3600, "hour")
}

// backticked is the first command a fix names.
var backticked = regexp.MustCompile("`[^`]+`")

// hubURL finds a link in the hub's message.
var hubURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

// inWebApp gives a refusal the web app's page where the person does it, in place of the web app's home.
func inWebApp(err error, url string) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.status == http.StatusForbidden {
		hub, _ := currentHub()
		return hubError(ae, hub, url)
	}
	return err
}

// fail reports a failed command and returns its exit code. For people, on stderr in the look of the others: what
// failed, what to do, and the web app's link. With JSON, the error object on stdout. A command that already said what
// failed (errSilent) exits 1 and says nothing more.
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
		if e.retryAfter > 0 {
			body = append(body, field{"retryAfter", e.retryAfter})
		}
		_ = printJSON(object{{"error", body}})
		return e.exit
	}
	c := colorDepth(os.Stderr)
	lines := append([]string{""}, markedRowAt(c.mark(checkFail), nil, "", 5, plain(e.message))...)
	// A fix the message already gives, such as "Run `line-lx login`.", isn't said twice.
	if cmd := backticked.FindString(e.fix); e.fix != "" && !strings.Contains(e.message, e.fix) && (cmd == "" || !strings.Contains(e.message, cmd)) {
		lines = append(lines, fixRow(c, 5, e.fix)...)
	}
	if e.url != "" && !strings.Contains(e.message, e.url) {
		lines = append(lines, paragraph(7, plain(e.url))...)
	}
	fmt.Fprintln(os.Stderr, strings.Join(lines, "\n"))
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
