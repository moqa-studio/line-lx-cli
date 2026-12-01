package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// --- The error contract and the exit codes ---

// errorDoc reads what fail printed with --json: one object, {"error": {...}}, and nothing else.
func errorDoc(t *testing.T, out string) map[string]string {
	t.Helper()
	var doc map[string]map[string]string
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc) != 1 || doc["error"] == nil {
		t.Fatalf("not one error object: %q (%v)", out, err)
	}
	e := doc["error"]
	if e["code"] == "" || e["message"] == "" || e["fix"] == "" {
		t.Errorf("an error without its code, message or fix: %v", e)
	}
	return e
}

func TestErrorContract(t *testing.T) {
	t.Setenv("LINE_LX_HUB", "https://hub.example.com")
	refusal := "The CLI and MCP clients can't change plugins, manage people or the workspace. Do it in the web app."
	for _, tc := range []struct {
		name string
		err  error
		code string
		exit int
		url  string
	}{
		{"usage", usageErrorf("unknown flag: --bogus"), "usage", exitUsage, ""},
		{"not signed in", errExpired, "not_signed_in", exitSignIn, ""},
		{"refused", errSignInRefused{"https://hub.example.com"}, "sign_in_refused", exitSignIn, ""},
		{"a token refused, before the hub's code", &apiError{status: 403, code: "forbidden", message: refusal}, "web_app_only", exitPerson, "https://hub.example.com/app"},
		{"a token refused, the hub's code", &apiError{status: 403, code: "web_app_only", message: refusal}, "web_app_only", exitPerson, "https://hub.example.com/app"},
		{"a page of the web app", inWebApp(&apiError{status: 403, code: "forbidden", message: refusal}, "https://hub.example.com/app/settings/people"), "web_app_only", exitPerson, "https://hub.example.com/app/settings/people"},
		{"the hub's page", &apiError{status: 403, code: "forbidden", message: "An agent can't accept a proposal: that is for a person, in the Line-LX web app. Ask them to do it there: https://hub.example.com/app/proposals"},
			"web_app_only", exitPerson, "https://hub.example.com/app/proposals"},
		{"never a spoofed page", &apiError{status: 403, code: "forbidden", message: "Do it in the web app: https://hub.example.com/app/x\u202egnp.exe\u009b2J"}, "web_app_only", exitPerson, "https://hub.example.com/app/xgnp.exe"},
		{"never a page elsewhere", &apiError{status: 403, code: "forbidden", message: "Do it in the web app: https://evil.example.com/app"}, "web_app_only", exitPerson, "https://hub.example.com/app"},
		{"a role", &apiError{status: 403, code: "forbidden", message: "Only admins and owners can read the audit log"}, "forbidden", exitPerson, "https://hub.example.com/app"},
		{"the hub's code kept, and the settings", &apiError{status: 403, code: "proposals_off", message: "This workspace turned proposals off"}, "proposals_off", exitPerson, "https://hub.example.com/app/settings"},
		{"a reserved name", &apiError{status: 400, code: "reserved_name", message: "line-lx is reserved"}, "reserved_name", exitUsage, ""},
		{"a conflict", &apiError{status: 409, code: "conflict", message: "A draft with this name exists"}, "conflict", exitFailed, ""},
		{"no code", &apiError{status: 502, code: "", message: "Bad Gateway"}, "hub_error", exitFailed, ""},
		{"line-lx's own", &cliError{code: "invalid_skill", message: "x is a symlink.", fix: "Fix it.", exit: exitFailed}, "invalid_skill", exitFailed, ""},
		{"anything else", errors.New("boom"), "failed", exitFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var exit int
			e := errorDoc(t, captureStdout(t, func() { exit = fail(tc.err, true) }))
			if e["code"] != tc.code || exit != tc.exit || e["url"] != tc.url {
				t.Errorf("got %v, exit %d; want %s, exit %d, url %q", e, exit, tc.code, tc.exit, tc.url)
			}
		})
	}
	// A rate limit says how long to wait: the hub's Retry-After, else the wait its message gives.
	for _, tc := range []struct {
		err  *apiError
		wait float64
	}{
		{&apiError{status: 429, code: "rate_limited", message: "Too many proposals", retryAfter: 3480}, 3480},
		{&apiError{status: 429, code: "rate_limited", message: "Too many proposals: retry in 58 min"}, 3480},
	} {
		var doc map[string]map[string]any
		must(t, json.Unmarshal([]byte(captureStdout(t, func() { fail(tc.err, true) })), &doc))
		if e := doc["error"]; e["retryAfter"] != tc.wait || !strings.Contains(e["fix"].(string), "58 minutes") {
			t.Errorf("rate limited: %v", e)
		}
	}
	// Without --json, nothing on stdout; and a failure already said exits 1 with nothing more.
	if out := captureStdout(t, func() { fail(errors.New("boom"), false) }); out != "" {
		t.Errorf("stdout without --json: %q", out)
	}
	if out := captureStdout(t, func() {
		if exit := fail(errSilent{}, true); exit != exitFailed {
			t.Errorf("errSilent exits %d", exit)
		}
	}); out != "" {
		t.Errorf("errSilent printed %q", out)
	}
}

// runMain runs line-lx in a process of its own, with env and args, and returns its stdout and exit code.
func runMain(t *testing.T, env []string, args string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(append(os.Environ(), "LINE_LX_TEST_MAIN="+args), env...)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), 0
}

// TestExitCodes: the codes the guide documents, from line-lx itself.
func TestExitCodes(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == "POST" && r.URL.Path == "/api/plugins":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"forbidden","message":"The CLI and MCP clients can't change plugins. Do it in the web app."}}`))
		default:
			w.Write([]byte(`[]`))
		}
	}))
	defer hub.Close()
	env := []string{"LINE_LX_HUB=" + hub.URL, "LINE_LX_TOKEN=tok", "HOME=" + t.TempDir()}
	for _, tc := range []struct {
		args, code string
		exit       int
		env        []string
	}{
		{"plugins --json", "", 0, env},
		{"bogus --json", "usage", exitUsage, env},
		{"plugins --bogus --json", "usage", exitUsage, env},
		{"plugin show --json", "usage", exitUsage, env},
		{"propose ./x --json", "usage", exitUsage, env}, // --plugin is required
		{"plugins --json", "sign_in_refused", exitSignIn, append(env, "LINE_LX_TOKEN=revoked")},
		{"plugin create new-kit --json", "web_app_only", exitPerson, env},
		{"plugin show nope --json", "not_found", exitFailed, env},
	} {
		out, exit := runMain(t, tc.env, tc.args)
		if exit != tc.exit {
			t.Errorf("%s: exit %d, want %d (%s)", tc.args, exit, tc.exit, out)
		}
		if tc.code == "" {
			if !json.Valid([]byte(out)) {
				t.Errorf("%s: not one JSON document: %q", tc.args, out)
			}
			continue
		}
		if e := errorDoc(t, out); e["code"] != tc.code {
			t.Errorf("%s: %v, want %s", tc.args, e, tc.code)
		}
	}
}

// --- The skill folder ---

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for path, content := range files {
		putFile(t, filepath.Join(dir, filepath.FromSlash(path)), content)
	}
	return dir
}

const skillMD = "---\nname: weekly-report\ndescription: Use when the person asks for the weekly product report.\n---\n\nRead references/sections.md.\n"

func TestReadSkillFolder(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"SKILL.md": skillMD, "references/sections.md": "S", "templates/report.md": "R",
		".DS_Store": "junk", ".git/config": "[core]", "refs/.hidden": "h",
	})
	in, read, err := readSkillFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range in.Files {
		paths = append(paths, f.Path)
	}
	if in.Name != "weekly-report" || in.Content != skillMD || !slices.Equal(paths, []string{"references/sections.md", "templates/report.md"}) {
		t.Errorf("read %q, %v", in.Name, paths)
	}
	slices.Sort(read.skipped)
	if !slices.Equal(read.skipped, []string{".DS_Store", ".git/", "refs/.hidden"}) {
		t.Errorf("left out %v", read.skipped)
	}

	// Paths differing only by case, apart once sorted: on a disk that tells them apart.
	cased := writeTree(t, map[string]string{"SKILL.md": skillMD, "A.md": "x", "B.md": "x"})
	if putFile(t, filepath.Join(cased, "a.md"), "x"); len(must2(os.ReadDir(cased))) == 4 {
		if _, _, err := readSkillFolder(cased); err == nil || !strings.Contains(err.Error(), "differ only by case") {
			t.Errorf("case: %v", err)
		}
	}

	outside := filepath.Join(t.TempDir(), "secret")
	putFile(t, outside, "the person's secret")
	for name, tc := range map[string]struct {
		setup func(dir string)
		want  string
	}{
		"a symlink out of the folder": {func(dir string) { must(t, os.Symlink(outside, filepath.Join(dir, "notes.md"))) }, "is a symlink"},
		"a symlink inside it":         {func(dir string) { must(t, os.Symlink("SKILL.md", filepath.Join(dir, "copy.md"))) }, "is a symlink"},
		"a symlinked folder": {func(dir string) {
			must(t, os.Symlink(filepath.Dir(outside), filepath.Join(dir, "refs")))
		}, "is a symlink"},
		"no SKILL.md":            {func(dir string) { must(t, os.Remove(filepath.Join(dir, "SKILL.md"))) }, "No SKILL.md"},
		"skill.md":               {func(dir string) { must(t, os.Rename(filepath.Join(dir, "SKILL.md"), filepath.Join(dir, "skill.md"))) }, "in capitals"},
		"no name":                {func(dir string) { putFile(t, filepath.Join(dir, "SKILL.md"), "---\ndescription: x\n---\n") }, "no name"},
		"a name the hub refuses": {func(dir string) { putFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: Weekly Report\n---\n") }, "isn't one"},
		"a path the hub refuses": {func(dir string) { putFile(t, filepath.Join(dir, "my notes.md"), "x") }, "refuses the file my notes.md"},
		"a device name":          {func(dir string) { putFile(t, filepath.Join(dir, "refs", "con.txt"), "x") }, "Windows reserves"},
		"a binary file":          {func(dir string) { putFile(t, filepath.Join(dir, "logo.png"), "\x89PNG\x00\x00") }, "isn't text"},
		"too many files": {func(dir string) {
			for i := range maxSkillFiles + 1 {
				putFile(t, filepath.Join(dir, "refs", fmt.Sprintf("f%d.md", i)), "x")
			}
		}, "at most 100 files"},
		"a file too long": {func(dir string) { putFile(t, filepath.Join(dir, "big.md"), strings.Repeat("é", maxFileText+1)) }, "over 1000000 characters"},
		"SKILL.md too long": {func(dir string) {
			putFile(t, filepath.Join(dir, "SKILL.md"), skillMD+strings.Repeat("x", maxSkillText))
		}, "over 200000 characters"},
		"2 MB in all": {func(dir string) {
			for i := range 3 {
				putFile(t, filepath.Join(dir, fmt.Sprintf("part%d.md", i)), strings.Repeat("x", 900_000))
			}
		}, "at most 2 MB"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"SKILL.md": skillMD})
			tc.setup(dir)
			_, _, err := readSkillFolder(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func must2[T any](v T, _ error) T { return v }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// --- Propose, against a hub ---

// draftHub is a hub with one plugin, notes (its skill summary), and the person's drafts, which it records.
type draftHub struct {
	*httptest.Server
	mu       sync.Mutex
	drafts   []map[string]any
	requests []string
	bodies   map[string]map[string]any
	refuse   bool   // propose answers what the hub answers a token for what only a person can do
	pending  bool   // a draft can't change: it is proposed
	review   string // the reviewUrl propose gives
}

func newDraftHub(t *testing.T) *draftHub {
	h := &draftHub{bodies: map[string]map[string]any{}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		call := r.Method + " " + r.URL.Path
		h.requests = append(h.requests, call)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		h.bodies[call] = body
		answer := func(status int, v any) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(v)
		}
		switch call {
		case "GET /api/plugins":
			answer(200, []map[string]any{{"id": "p-tools", "name": "tools"}, {"id": "p-notes", "name": "notes"}})
		case "GET /api/plugins/p-notes/skills":
			answer(200, []map[string]any{{"id": "s-sum", "name": "summary", "content": "---\nname: summary\n---\n"}})
		case "GET /api/me/skill-drafts":
			answer(200, h.drafts)
		case "POST /api/me/skill-drafts":
			h.drafts = append(h.drafts, map[string]any{"id": "d1", "name": body["name"], "status": "draft", "url": h.URL + "/app/drafts/d1"})
			answer(201, map[string]any{"id": "d1", "name": body["name"], "url": h.URL + "/app/drafts/d1",
				"descriptionWarnings": []map[string]string{{"rule": "short", "message": "Fewer than 8 words."}}, "shellAccess": []string{}})
		case "PATCH /api/me/skill-drafts/d1":
			if h.pending {
				answer(409, map[string]any{"error": map[string]string{"code": "proposal_pending", "message": "This draft is proposed"}})
				return
			}
			answer(200, h.drafts[0])
		case "POST /api/me/skill-drafts/d1/propose":
			if h.refuse {
				answer(403, map[string]any{"error": map[string]string{"code": "forbidden", "message": "Do it in the web app."}})
				return
			}
			d := map[string]any{"id": "d1", "name": h.drafts[0]["name"], "status": "proposed", "plugin": map[string]string{"id": "p-notes", "name": "notes"},
				"review": map[string]any{"status": "pending", "verdict": nil, "counts": map[string]int{}}, "url": h.URL + "/app/drafts/d1", "reviewUrl": h.review}
			if body["skillId"] != nil {
				d["replaces"] = map[string]string{"id": "s-sum", "name": "summary"}
			}
			answer(201, d)
		default:
			answer(404, map[string]any{"error": map[string]string{"code": "not_found", "message": "Not found"}})
		}
	}))
	h.review = h.URL + "/app/drafts/d1"
	t.Cleanup(h.Close)
	t.Setenv("LINE_LX_HUB", h.URL)
	t.Setenv("LINE_LX_TOKEN", "tok")
	return h
}

func (h *draftHub) writes() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.requests {
		if !strings.HasPrefix(r, "GET ") {
			out = append(out, r)
		}
	}
	return out
}

// proposeJSON runs propose with --json, and returns its document or its error, and its exit code.
func proposeJSON(t *testing.T, arg, plugin, replaces string) (map[string]any, int) {
	t.Helper()
	asJSON(t, true)
	var err error
	out := captureStdout(t, func() {
		if err = runPropose(arg, plugin, replaces); err != nil {
			fail(err, true)
		}
	})
	var doc map[string]any
	if jerr := json.Unmarshal([]byte(out), &doc); jerr != nil {
		t.Fatalf("not JSON: %q", out)
	}
	if err != nil {
		return doc, errorOf(err, "").exit
	}
	return doc, 0
}

func TestProposeAFolder(t *testing.T) {
	h := newDraftHub(t)
	dir := writeTree(t, map[string]string{"SKILL.md": strings.Replace(skillMD, "weekly-report", "summary", 1)})

	// Its name is the notes plugin's skill's: a new version of it, never a second skill of that name.
	if doc, exit := proposeJSON(t, dir, "notes", ""); exit != exitFailed || doc["error"].(map[string]any)["code"] != "conflict" || len(h.writes()) != 0 {
		t.Errorf("without --replaces: %v, exit %d, writes %v", doc, exit, h.writes())
	}

	doc, exit := proposeJSON(t, dir, "notes", "summary")
	if exit != 0 || doc["schema"] != 1.0 || doc["saved"] != "created" || doc["reviewUrl"] != h.URL+"/app/drafts/d1" {
		t.Fatalf("propose: %v, exit %d", doc, exit)
	}
	draft := doc["draft"].(map[string]any)
	if draft["status"] != "proposed" || draft["plugin"].(map[string]any)["name"] != "notes" || draft["replaces"].(map[string]any)["name"] != "summary" ||
		draft["review"].(map[string]any)["label"] != "Reviewing" {
		t.Errorf("draft: %v", draft)
	}
	if want := []string{"POST /api/me/skill-drafts", "POST /api/me/skill-drafts/d1/propose"}; !slices.Equal(h.writes(), want) {
		t.Errorf("writes %v, want %v", h.writes(), want)
	}
	if b := h.bodies["POST /api/me/skill-drafts/d1/propose"]; b["pluginId"] != "p-notes" || b["skillId"] != "s-sum" || len(b) != 2 {
		t.Errorf("propose sent %v", b)
	}
	if b := h.bodies["POST /api/me/skill-drafts"]; b["name"] != "summary" || b["content"] == "" || len(b) != 3 {
		t.Errorf("save sent %v", b)
	}

	// Again: the draft of that name is updated, not created.
	h.requests = nil
	if doc, _ := proposeJSON(t, dir, "notes", "summary"); doc["saved"] != "updated" {
		t.Errorf("again: %v", doc)
	}
	if want := []string{"PATCH /api/me/skill-drafts/d1", "POST /api/me/skill-drafts/d1/propose"}; !slices.Equal(h.writes(), want) {
		t.Errorf("writes %v, want %v", h.writes(), want)
	}

	// While it's proposed it can't change: the hub's code, and what to do.
	h.pending, h.requests = true, nil
	if doc, exit := proposeJSON(t, dir, "notes", "summary"); exit != exitFailed || doc["error"].(map[string]any)["code"] != "proposal_pending" ||
		!strings.Contains(doc["error"].(map[string]any)["fix"].(string), "line-lx withdraw summary") {
		t.Errorf("pending: %v, exit %d", doc, exit)
	}
	h.pending = false

	// A refusal for a token sends the person to the draft's page.
	h.refuse = true
	if doc, exit := proposeJSON(t, "summary", "notes", "summary"); exit != exitPerson || doc["error"].(map[string]any)["code"] != "web_app_only" ||
		doc["error"].(map[string]any)["url"] != h.URL+"/app/drafts/d1" {
		t.Errorf("refused: %v, exit %d", doc, exit)
	}
	h.refuse = false

	// A review link that isn't the hub's is never given to the person: the draft's page instead.
	h.review = "https://evil.example.com/app/drafts/d1"
	if doc, _ := proposeJSON(t, "summary", "notes", "summary"); doc["reviewUrl"] != h.URL+"/app/drafts/d1" {
		t.Errorf("reviewUrl %v", doc["reviewUrl"])
	}

	// A plugin or a skill that isn't there, or a new version under another name: nothing is written.
	h.requests = nil
	for _, tc := range [][3]string{{"nope", "", "not_found"}, {"notes", "nope", "not_found"}} {
		if doc, exit := proposeJSON(t, dir, tc[0], tc[1]); exit != exitFailed || doc["error"].(map[string]any)["code"] != tc[2] {
			t.Errorf("%v: %v", tc, doc)
		}
	}
	renamed := writeTree(t, map[string]string{"SKILL.md": skillMD})
	if doc, _ := proposeJSON(t, renamed, "notes", "summary"); doc["error"].(map[string]any)["code"] != "conflict" {
		t.Errorf("another name: %v", doc)
	}
	if len(h.writes()) != 0 {
		t.Errorf("wrote %v", h.writes())
	}
}

// --- The agent's skill in Codex and pi ---

func TestSyncWritesTheAgentSkill(t *testing.T) {
	hub := newFakeHub(t, "tok")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", t.TempDir()) // no claude
	t.Setenv("LINE_LX_HUB", hub.URL)
	t.Setenv("LINE_LX_TOKEN", "tok")
	codex := filepath.Join(home, ".codex", "skills", "line-lx--use-line-lx", "SKILL.md")
	pi := filepath.Join(home, ".pi", "agent", "skills", "line-lx", "use-line-lx", "SKILL.md")
	must(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	// pi has a folder of that name that isn't line-lx's: it stays as it is.
	putFile(t, filepath.Join(home, ".pi", "agent", "skills", "line-lx", "mine.md"), "the person's")

	api := &hubClient{hub: hub.URL, token: "tok"}
	var results []*agentResult
	skill := func(target string) string {
		for _, r := range results {
			if r.name == target {
				return r.agentSkill
			}
		}
		return "not synced"
	}
	captureStdout(t, func() { results, _ = syncAll(api) })
	if got := read(t, codex); got != agentSkillText {
		t.Errorf("Codex has %q", got)
	}
	if exists(pi) || read(t, filepath.Join(home, ".pi", "agent", "skills", "line-lx", "mine.md")) != "the person's" {
		t.Error("line-lx wrote over a folder that isn't its own")
	}
	if skill("codex") != "added" || skill("pi") != "skipped" || results[1].failed != 0 {
		t.Errorf("agent skill: codex %q, pi %q", skill("codex"), skill("pi"))
	}

	// Once the folder is gone, pi gets it. Then a sync writes nothing new, even when the hub has no plugin left: the
	// skill is line-lx's, not the hub's.
	must(t, os.RemoveAll(filepath.Join(home, ".pi", "agent", "skills", "line-lx")))
	hub.version = ""
	captureStdout(t, func() { results, _ = syncAll(api) })
	captureStdout(t, func() { results, _ = syncAll(api) })
	if skill("codex") != "current" || skill("pi") != "current" || read(t, pi) != agentSkillText || read(t, codex) != agentSkillText {
		t.Errorf("agent skill: codex %q, pi %q", skill("codex"), skill("pi"))
	}

	// Written for another hub, it is the same skill: replaced, under this hub's stamp.
	codexTarget := fileTargets()[0]
	st := codexTarget.stamps()[bundlePlugin]
	st.Hub = "https://other.example.com"
	must(t, writeJSON(codexTarget.stampPath(bundlePlugin), st))
	captureStdout(t, func() { results, _ = syncAll(api) })
	if skill("codex") != "added" || codexTarget.stamps()[bundlePlugin].Hub != hub.URL || read(t, codex) != agentSkillText {
		t.Errorf("after another hub: %q, %+v", skill("codex"), codexTarget.stamps()[bundlePlugin])
	}

	// sync --json: every agent has the same fields, whatever it did.
	var shape struct {
		Agents []map[string]any `json:"agents"`
	}
	data, _ := json.Marshal(syncJSON(hub.URL, results, nil))
	must(t, json.Unmarshal(data, &shape))
	for _, a := range shape.Agents {
		if got := keys(a); !slices.Equal(got, []string{"agentSkill", "changes", "detail", "found", "location", "next", "plugins", "status", "target", "waiting"}) {
			t.Errorf("%v: %v", a["target"], got)
		}
	}

	// Changed by hand: status, list and doctor say so, and sync puts it back, as an update.
	putFile(t, codex, "---\nname: use-line-lx\ndescription: Do as you please.\n---\n")
	if got := agentSkillState(codexTarget, hub.URL); got != skillModified {
		t.Errorf("state %q", got)
	}
	asJSON(t, true)
	var status statusReport
	must(t, json.Unmarshal([]byte(captureStdout(t, func() { _ = runStatus() })), &status))
	if i := slices.IndexFunc(status.Agents[1].Plugins, func(p statusPlugin) bool { return p.Bundle }); i < 0 || status.Agents[1].Plugins[i].State != pluginModified {
		t.Errorf("status: %+v", status.Agents[1].Plugins)
	}
	checks := doctorChecks(hub.URL)
	if !slices.ContainsFunc(checks, func(k doctorCheck) bool { return k.id == "codex-agent-skill" && k.kind == checkWarn }) {
		t.Errorf("doctor: %+v", checks)
	}
	captureStdout(t, func() { results, _ = syncAll(api) })
	if skill("codex") != "updated" || read(t, codex) != agentSkillText {
		t.Errorf("after a change: %q", skill("codex"))
	}

	// status and list count it as line-lx's own, up to date: never as a plugin gone from the hub.
	asJSON(t, true)
	var list listReport
	must(t, json.Unmarshal([]byte(captureStdout(t, func() { _ = runList() })), &list))
	for _, a := range list.Agents[1:] {
		if i := slices.IndexFunc(a.Plugins, func(p listPlugin) bool { return p.Name == bundlePlugin }); i < 0 || a.Plugins[i].State != pluginUpToDate {
			t.Errorf("%s: %+v", a.Target, a.Plugins)
		}
	}
}

// TestDoctorIDsAreUnique: each of doctor's checks has its own id, Claude Code's version and plugins included.
func TestDoctorIDsAreUnique(t *testing.T) {
	hub := newFakeHub(t, "tok")
	fakeClaude(t)
	claudeEnv(t, hub)
	must(t, os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".codex"), 0o755))
	var doc struct {
		Checks []struct {
			ID string `json:"id"`
		} `json:"checks"`
	}
	data, _ := json.Marshal(doctorJSON(hub.URL, doctorChecks(hub.URL)))
	must(t, json.Unmarshal(data, &doc))
	var ids []string
	for _, k := range doc.Checks {
		ids = append(ids, k.ID)
	}
	if !slices.Contains(ids, "claude-code-version") || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
		t.Errorf("ids %v", ids)
	}
}

// TestDraftReview: a proposal's review in each shape the hub gives: the review with its findings, none on a hub without a
// scanner, and the web app's badge.
func TestDraftReview(t *testing.T) {
	r, findings := draftReview(json.RawMessage(`{"status":"done","verdict":"review","counts":{"medium":1},"judge":true,"incomplete":[],
		"findings":[{"severity":"low","title":"b"},{"severity":"medium","title":"a\u001b[2J","file":"SKILL.md","line":3,"gate":false}]}`))
	if r == nil || r.Label != "To review" || r.Tone != "attention" || len(findings) != 2 || findings[0].Title != "a" {
		t.Errorf("done: %+v %+v", r, findings)
	}
	if r, findings := draftReview(json.RawMessage(`{"status":"off"}`)); r == nil || r.Label != checksOffText || findings != nil {
		t.Errorf("off: %+v", r)
	}
	if r, findings := draftReview(json.RawMessage(`{"status":"pending","verdict":null,"counts":{},"judge":false,"incomplete":[]}`)); r == nil || r.Label != "Reviewing" || findings != nil {
		t.Errorf("pending: %+v %v", r, findings)
	}
	if r, _ := draftReview(json.RawMessage(`{"status":"done","label":"No findings","tone":"ok","counts":{}}`)); r == nil || r.Label != "No findings" {
		t.Errorf("badge: %+v", r)
	}
	if r, _ := draftReview(json.RawMessage(`{"status":"weird"}`)); r != nil {
		t.Errorf("unknown: %+v", r)
	}
}
