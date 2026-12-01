package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// --- Drafts and proposals: what the person's agent writes. ---
//
// An agent writes a skill as a folder: SKILL.md and its files. `draft save` reads it with the hub's own limits and
// saves it as the person's private draft, which nobody else sees and nothing delivers. `propose` asks a plugin's
// maintainers to add it, as a new skill or a new version of one: the hub reviews it, and only a person accepts it, in
// the web app. line-lx never accepts, publishes or decides anything.

// The hub's limits on a skill (back/src/schemas.ts), in its own units: a JavaScript string's length (UTF-16 code
// units). A folder over them is refused here, with the file that breaks them, before anything is sent.
const (
	maxSkillText   = 200_000   // SKILL.md
	maxSkillFiles  = 100       // files besides SKILL.md
	maxFileText    = 1_000_000 // each file
	maxFilePath    = 255
	maxDraftBody   = 2_000_000 // the request: the hub's 2 MB body limit
	maxFolderItems = 2_000     // files and folders looked at: a bigger tree isn't a skill
)

// draftInput is what the hub saves: the skill's name (its SKILL.md's), SKILL.md, and its files.
type draftInput struct {
	Name    string      `json:"name"`
	Content string      `json:"content"`
	Files   []skillFile `json:"files"`
}

// folderRead is what reading a skill folder found besides the skill: what it left out, and the size of it all.
type folderRead struct {
	dir     string
	skipped []string // hidden files and folders, left out
	bytes   int
}

// skillFolderError is a folder line-lx won't send, and why.
func skillFolderError(format string, a ...any) error {
	return &cliError{code: "invalid_skill", message: fmt.Sprintf(format, a...),
		fix: "Fix the skill folder: SKILL.md at its top, and files with plain relative names (letters, digits, ., _ and -).", exit: exitFailed}
}

// segmentRule and windowsReserved are the hub's rules for a file path's segments (back/src/lib/paths.ts).
var (
	segmentRule     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	windowsReserved = regexp.MustCompile(`(?i)^(?:con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\..*)?$`)
)

// pathProblem is why the hub would refuse a file's path, or "".
func pathProblem(p string) string {
	if utf16Len(p) > maxFilePath {
		return fmt.Sprintf("its path is over %d characters", maxFilePath)
	}
	for _, s := range strings.Split(p, "/") {
		switch {
		case !segmentRule.MatchString(s):
			return fmt.Sprintf("%q: use letters, digits, \".\", \"_\" and \"-\", starting with a letter, a digit or \"_\"", s)
		case strings.HasSuffix(s, "."):
			return fmt.Sprintf("%q: a name can't end with \".\"", s)
		case windowsReserved.MatchString(s):
			return fmt.Sprintf("%q: Windows reserves this name", s)
		}
	}
	return ""
}

// utf16Len is a string's length as the hub's JavaScript counts it.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// readSkillFolder reads a skill folder as the hub will check it: SKILL.md at its top, and every other plain file as
// one of its files, at its path inside the folder. Hidden files and folders (a name starting with ".") are left out
// and said. A symlink, a special file, a binary file, a path the hub refuses or a limit passed refuses the whole folder:
// line-lx never sends part of a skill, and never reads outside the folder.
func readSkillFolder(dir string) (draftInput, folderRead, error) {
	read := folderRead{dir: dir}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return draftInput{}, read, skillFolderError("%s isn't a folder.", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return draftInput{}, read, skillFolderError("Can't open %s: %v", dir, err)
	}
	defer root.Close()

	var in draftInput
	var items int
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		shown := clean(rel) // a file's name can hold anything: never an escape sequence on the terminal
		if err != nil {
			return skillFolderError("Can't read %s: %v", shown, err)
		}
		if rel == "." {
			return nil
		}
		if items++; items > maxFolderItems {
			return skillFolderError("%s holds over %d files and folders: that isn't a skill folder.", dir, maxFolderItems)
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				read.skipped = append(read.skipped, shown+"/")
				return fs.SkipDir
			}
			read.skipped = append(read.skipped, shown)
			return nil
		}
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			return skillFolderError("%s is a symlink: line-lx sends only the folder's own files.", shown)
		case d.IsDir():
			return nil
		case !t.IsRegular():
			return skillFolderError("%s isn't a plain file.", shown)
		}
		isSkill := rel == "SKILL.md"
		switch {
		case !isSkill && strings.EqualFold(rel, "SKILL.md"):
			return skillFolderError("Name the skill's file SKILL.md, in capitals, not %s.", shown)
		case !isSkill:
			if why := pathProblem(rel); why != "" {
				return skillFolderError("The hub refuses the file %s: %s.", shown, why)
			}
			if len(in.Files) == maxSkillFiles {
				return skillFolderError("A skill has at most %d files besides SKILL.md.", maxSkillFiles)
			}
		}
		limit := maxFileText
		if isSkill {
			limit = maxSkillText
		}
		text, err := readText(root, rel, limit)
		if err != nil {
			return err
		}
		if read.bytes += len(text); read.bytes > maxDraftBody {
			return &cliError{code: "payload_too_large", message: "The skill is over 2 MB with its files: the hub takes at most 2 MB.", fix: fixes["payload_too_large"], exit: exitFailed}
		}
		if isSkill {
			in.Content = text
		} else {
			in.Files = append(in.Files, skillFile{Path: rel, Content: text})
		}
		return nil
	})
	if err != nil {
		return draftInput{}, read, err
	}
	if in.Content == "" {
		return draftInput{}, read, skillFolderError("No SKILL.md at the top of %s.", dir)
	}
	in.Name = frontmatterField(in.Content, "name")
	switch {
	case in.Name == "":
		return draftInput{}, read, &cliError{code: "invalid_frontmatter", message: "SKILL.md has no name in its frontmatter.", fix: fixes["invalid_frontmatter"], exit: exitFailed}
	case !validName(in.Name):
		return draftInput{}, read, badName("skill", in.Name)
	}
	if in.Files == nil {
		in.Files = []skillFile{}
	}
	slices.SortFunc(in.Files, func(a, b skillFile) int { return strings.Compare(a.Path, b.Path) })
	// What one disk can't hold, and the hub refuses: two paths differing only by case, or a file that is also a folder.
	keys := map[string]string{}
	for _, f := range in.Files {
		key := strings.ToLower(f.Path)
		if other, ok := keys[key]; ok {
			return draftInput{}, read, skillFolderError("%s and %s differ only by case: the hub keeps one file per path.", other, f.Path)
		}
		keys[key] = f.Path
	}
	for _, f := range in.Files {
		parts := strings.Split(strings.ToLower(f.Path), "/")
		for j := 1; j < len(parts); j++ {
			if _, ok := keys[strings.Join(parts[:j], "/")]; ok {
				return draftInput{}, read, skillFolderError("%s is a file, so it can't also be the folder of %s.", strings.Join(parts[:j], "/"), f.Path)
			}
		}
	}
	if body, _ := json.Marshal(in); len(body) > maxDraftBody {
		return draftInput{}, read, &cliError{code: "payload_too_large", message: fmt.Sprintf("The skill is %s with its files: the hub takes at most 2 MB.", size(len(body))), fix: fixes["payload_too_large"], exit: exitFailed}
	}
	return in, read, nil
}

// readText reads a file of the folder as text of at most limit characters, through root: never outside it.
func readText(root *os.Root, rel string, limit int) (string, error) {
	shown := clean(rel)
	f, err := root.Open(rel)
	if err != nil {
		return "", skillFolderError("Can't read %s: %v", shown, err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", skillFolderError("%s isn't a plain file.", shown)
	}
	// A UTF-16 code unit takes at least one byte, and at most 3 in UTF-8.
	data, err := io.ReadAll(io.LimitReader(f, int64(3*limit+1)))
	if err != nil {
		return "", skillFolderError("Can't read %s: %v", shown, err)
	}
	switch {
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return "", skillFolderError("%s isn't text (a binary file?): a skill's files are text.", shown)
	case utf16Len(string(data)) > limit:
		return "", skillFolderError("%s is over %d characters: the hub's limit.", shown, limit)
	}
	return string(data), nil
}

// frontmatterField is a `key:` of a SKILL.md's frontmatter as written on its line, or "".
func frontmatterField(content, key string) string {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "---") {
			break
		}
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), key+":"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// --- The hub's drafts ---

// apiDraft is a draft from the hub's /api/me/skill-drafts routes. The proposal fields are MOQA-778's contract.
type apiDraft struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Status      string    `json:"status"` // draft, proposed, accepted or rejected
	Plugin      *draftRef `json:"plugin"`
	Replaces    *draftRef `json:"replaces"`
	CreatedAt   string    `json:"createdAt"`
	ProposedAt  *string   `json:"proposedAt"`
	Decision    *struct {
		By *struct {
			Name *string `json:"name"` // null once they are deleted
		} `json:"by"`
		At     string  `json:"at"`
		Reason *string `json:"reason"`
	} `json:"decision"`
	Review              json.RawMessage      `json:"review"`
	URL                 string               `json:"url"`
	ReviewURL           string               `json:"reviewUrl"`
	Content             string               `json:"content"`
	Files               json.RawMessage      `json:"files"` // how many in the list; the files themselves in one draft
	DescriptionWarnings []descriptionWarning `json:"descriptionWarnings"`
	ShellAccess         []string             `json:"shellAccess"`
}

type draftRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// draftOut is a draft in --json.
type draftOut struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Status      string        `json:"status"`
	Plugin      *draftRef     `json:"plugin"`
	Replaces    *draftRef     `json:"replaces"`
	CreatedAt   *time.Time    `json:"createdAt"`
	ProposedAt  *time.Time    `json:"proposedAt"`
	Decision    *decisionOut  `json:"decision"`
	Review      *statusReview `json:"review"`
	Findings    []findingOut  `json:"findings"` // what the review found, when the hub gives it to the author: else null
	URL         string        `json:"url"`
}

type decisionOut struct {
	By     *string    `json:"by"`
	At     *time.Time `json:"at"`
	Reason *string    `json:"reason"`
}

// draftJSON checks a draft from the hub: names valid, text cleaned and bounded, a link on the hub only.
func draftJSON(hub string, d apiDraft) draftOut {
	out := draftOut{ID: d.ID, Name: d.Name, Description: bounded(d.Description, maxDescription), Status: bounded(d.Status, 20),
		Plugin: checkedRef(d.Plugin), Replaces: checkedRef(d.Replaces), CreatedAt: parseTime(&d.CreatedAt), ProposedAt: parseTime(d.ProposedAt),
		URL: hubLink(hub, d.URL, webApp(hub, "/drafts/"+url.PathEscape(d.ID)))}
	if out.Status == "" {
		out.Status = "draft"
	}
	out.Review, out.Findings = draftReview(d.Review)
	if d.Decision != nil {
		out.Decision = &decisionOut{At: parseTime(&d.Decision.At), Reason: boundedPtr(d.Decision.Reason, 1000)}
		if d.Decision.By != nil && d.Decision.By.Name != nil {
			out.Decision.By = boundedPtr(d.Decision.By.Name, 100)
		}
	}
	return out
}

func checkedRef(r *draftRef) *draftRef {
	if r == nil || !validName(r.Name) {
		return nil
	}
	return &draftRef{ID: r.ID, Name: r.Name}
}

// hubLink is a link the hub gave, when it is on the hub (else, or without one, fallback): line-lx tells the person to
// open it, so it never points elsewhere.
func hubLink(hub, link, fallback string) string {
	if link != "" && onHub(link, hub) && !strings.ContainsAny(link, " \t\r\n") {
		return clean(link)
	}
	return fallback
}

// checksOffText is what a review says on a hub that runs no scanner, in the web app's words.
const checksOffText = "Safety checks are off on this hub"

// draftReview reads a draft's review, the hub's MOQA-778 shape: the review itself (status, verdict, counts…, and the
// findings when the hub gives them to the author), which line-lx words as the web app does; {status: "off"} on a hub
// with no scanner; or the web app's badge (label, tone, counts), as status's skills have it. Anything else is no
// review. Findings are nil when the hub didn't give them.
func draftReview(raw json.RawMessage) (*statusReview, []findingOut) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var shape struct {
		Status   string        `json:"status"`
		Label    *string       `json:"label"`
		Findings *[]apiFinding `json:"findings"`
	}
	if json.Unmarshal(raw, &shape) != nil {
		return nil, nil
	}
	var findings []findingOut
	if shape.Findings != nil {
		findings = findingsOf(*shape.Findings)
	}
	var r apiReview
	switch {
	case shape.Status == "off":
		return &statusReview{Status: "off", Label: checksOffText, Tone: "neutral"}, nil
	case shape.Label != nil:
		if b := checkedReview(raw); b != nil {
			return b, findings
		}
	case json.Unmarshal(raw, &r) == nil && slices.Contains([]string{"pending", "done", "failed"}, r.Status):
		return reviewBadge(&r), findings
	}
	return nil, nil
}

// listDrafts asks for the person's drafts, newest first as the hub gives them.
func listDrafts(api *hubClient) ([]apiDraft, error) {
	var all []apiDraft
	if err := api.do("GET", "/api/me/skill-drafts", nil, &all); err != nil {
		return nil, inWebApp(err, webApp(api.hub, "/drafts"))
	}
	return slices.DeleteFunc(all, func(d apiDraft) bool { return !validName(d.Name) || d.ID == "" }), nil
}

// findDraft is the person's draft of that name.
func findDraft(api *hubClient, name string) (apiDraft, error) {
	if !validName(name) {
		return apiDraft{}, badName("draft", name)
	}
	drafts, err := listDrafts(api)
	if err != nil {
		return apiDraft{}, err
	}
	for _, d := range drafts {
		if d.Name == name {
			return d, nil
		}
	}
	return apiDraft{}, &cliError{code: "not_found", message: "You have no draft named " + name + ".", fix: "Run `line-lx proposals` for your drafts' names.", exit: exitFailed}
}

func draftPath(id string) string { return "/api/me/skill-drafts/" + url.PathEscape(id) }

// saveDraft saves a skill as the person's draft: it updates their draft of that name, or creates one. It returns
// what it did, created or updated, and the draft.
func saveDraft(api *hubClient, in draftInput) (string, apiDraft, error) {
	drafts, err := listDrafts(api)
	if err != nil {
		return "", apiDraft{}, err
	}
	var saved apiDraft
	for _, d := range drafts {
		if d.Name != in.Name {
			continue
		}
		err := api.do("PATCH", draftPath(d.ID), map[string]any{"content": in.Content, "files": in.Files}, &saved)
		var ae *apiError
		if errors.As(err, &ae) && ae.code == "proposal_pending" {
			return "", apiDraft{}, &cliError{code: "proposal_pending", message: clean(ae.message), exit: exitFailed,
				fix: "Take it back first with `line-lx withdraw " + in.Name + "`, then propose it again."}
		}
		if err != nil {
			return "", apiDraft{}, inWebApp(err, webApp(api.hub, "/drafts"))
		}
		saved.ID, saved.Name = d.ID, d.Name
		if saved.URL == "" {
			saved.URL = d.URL
		}
		return "updated", saved, nil
	}
	if err := api.do("POST", "/api/me/skill-drafts", in, &saved); err != nil {
		return "", apiDraft{}, inWebApp(err, webApp(api.hub, "/drafts"))
	}
	saved.Name = in.Name
	return "created", saved, nil
}

// --- draft save ---

func runDraftSave(dir string) error {
	in, read, err := readSkillFolder(dir)
	if err != nil {
		return err
	}
	api, err := newHubClient()
	if err != nil {
		return err
	}
	action, d, err := saveDraft(api, in)
	if err != nil {
		return err
	}
	out := draftJSON(api.hub, d)
	warnings, shell := checkedWarnings(d.DescriptionWarnings), checkedShell(d.ShellAccess)
	abs, _ := filepath.Abs(dir)
	ws := actingIn(api)
	if jsonOut {
		return printJSON(doc(api.hub, object{{"workspace", ws}, {"action", action}, {"draft", map[string]string{"id": out.ID, "name": in.Name, "url": out.URL}}, {"folder", abs}, {"files", len(in.Files)}, {"bytes", read.bytes}, {"skipped", nonNil(read.skipped)}, {"descriptionWarnings", warnings}, {"shellAccess", shell}}))
	}
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, titled("draft save", ws.name()), []seg{{in.Name, c.dim}})
	fmt.Println()
	printLines(readRows(c, dir, in, read))
	printLines(checkRow(c, checkOK, "Saved", plain(in.Name), seg{" · your private draft" + ws.in() + ", " + action, c.dim}))
	printLines(warningRows(c, warnings, shell))
	fmt.Println()
	printLines(paragraph(2, plain("Only you see it. Run `line-lx propose "+in.Name+" --plugin <name>` to ask a plugin's maintainers to add it.")))
	printLines(paragraph(2, seg{out.URL, c.dim}))
	return nil
}

// workspaceRef is the workspace a token acts in: the person's active one, which they switch in the web app. Saving
// and proposing name it, so the agent and the person see where it went. Empty when the hub didn't say.
type workspaceRef struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

func actingIn(api *hubClient) *workspaceRef {
	slug, name := workspaceName(api)
	if slug == "" && name == "" {
		return nil
	}
	return &workspaceRef{slug, name}
}

func (w *workspaceRef) name() string {
	switch {
	case w == nil:
		return ""
	case w.Name != "":
		return w.Name
	}
	return w.Slug
}

// in is " in <workspace>", or "" when unknown.
func (w *workspaceRef) in() string {
	if w.name() == "" {
		return ""
	}
	return " in " + w.name()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// readRows says what reading the folder found: SKILL.md and how many files, their size, and what it left out.
func readRows(c painter, dir string, in draftInput, read folderRead) []string {
	what := "SKILL.md"
	if len(in.Files) > 0 {
		what += " and " + plural(len(in.Files), "file")
	}
	out := checkRow(c, checkOK, "Read", plain(tilde(dir)), seg{" · " + what + " · " + size(read.bytes), c.dim})
	if len(read.skipped) > 0 {
		out = append(out, noteRow(c, checkCol, "Left out, hidden: "+strings.Join(read.skipped, ", "))...)
	}
	return out
}

// warningRows are the hub's warnings on a saved skill: why an agent may not pick it, and what runs with no prompt.
func warningRows(c painter, warnings []descriptionWarning, shell []string) []string {
	var out []string
	for _, w := range warnings {
		out = append(out, checkRow(c, checkWarn, "Description", plain(w.Message))...)
	}
	for _, s := range shell {
		out = append(out, checkRow(c, checkWarn, "Shell access", plain(s), seg{" runs with no prompt while the skill is active.", c.dim})...)
	}
	return out
}

// --- propose ---

func runPropose(arg, pluginName, replaces string) error {
	if !validName(pluginName) {
		return badName("plugin", pluginName)
	}
	if replaces != "" && !validName(replaces) {
		return badName("skill", replaces)
	}
	// A folder on disk, else the name of a saved draft.
	info, statErr := os.Stat(arg)
	folder := statErr == nil && info.IsDir()
	if !folder && !validName(arg) {
		return skillFolderError("%s isn't a folder, nor the name of a draft.", arg)
	}
	var in draftInput
	var read folderRead
	if folder {
		var err error
		if in, read, err = readSkillFolder(arg); err != nil {
			return err
		}
	}
	api, err := newHubClient()
	if err != nil {
		return err
	}
	p, err := findPlugin(api, pluginName)
	if err != nil {
		return err
	}
	name := arg
	if folder {
		name = in.Name
	}
	skills, err := pluginSkills(api, p.ID)
	if err != nil {
		return err
	}
	var skillID string
	if replaces != "" {
		i := slices.IndexFunc(skills, func(s apiSkill) bool { return s.Name == replaces })
		if i < 0 {
			return &cliError{code: "not_found", message: pluginName + " has no skill named " + replaces + ".",
				fix: "Run `line-lx plugin show " + pluginName + "` for its skills, or leave --replaces out to propose a new skill.", exit: exitFailed}
		}
		skillID = skills[i].ID
		if replaces != name {
			return &cliError{code: "conflict", message: fmt.Sprintf("The draft is named %s and the skill %s: a new version keeps the skill's name.", name, replaces),
				fix: "Name it " + replaces + " in SKILL.md's frontmatter, then propose it again.", exit: exitFailed}
		}
	} else if slices.ContainsFunc(skills, func(s apiSkill) bool { return s.Name == name }) {
		return &cliError{code: "conflict", message: pluginName + " already has a skill named " + name + ".",
			fix: "Add `--replaces " + name + "` to propose a new version of it, or rename the skill.", exit: exitFailed}
	}

	saved := ""
	var d apiDraft
	if folder {
		if saved, d, err = saveDraft(api, in); err != nil {
			return err
		}
	} else if d, err = findDraft(api, name); err != nil {
		return err
	}
	body := map[string]string{"pluginId": p.ID}
	if skillID != "" {
		body["skillId"] = skillID
	}
	var proposed apiDraft
	if err := api.do("POST", draftPath(d.ID)+"/propose", body, &proposed); err != nil {
		return inWebApp(err, hubLink(api.hub, d.URL, webApp(api.hub, "/drafts")))
	}
	if proposed.ID == "" {
		proposed.ID = d.ID
	}
	if proposed.Name == "" {
		proposed.Name = d.Name
	}
	out := draftJSON(api.hub, proposed)
	if out.Plugin == nil {
		out.Plugin = &draftRef{ID: p.ID, Name: p.Name}
	}
	if out.Replaces == nil && skillID != "" {
		out.Replaces = &draftRef{ID: skillID, Name: replaces}
	}
	link := hubLink(api.hub, proposed.ReviewURL, out.URL)
	// The hub's warnings on the text as proposed, else the draft's as saved.
	warnings, shell := d.DescriptionWarnings, d.ShellAccess
	if proposed.DescriptionWarnings != nil {
		warnings = proposed.DescriptionWarnings
	}
	if proposed.ShellAccess != nil {
		shell = proposed.ShellAccess
	}
	ws := actingIn(api)
	if jsonOut {
		var s any
		if saved != "" {
			s = saved
		}
		return printJSON(doc(api.hub, object{{"workspace", ws}, {"saved", s}, {"draft", out}, {"reviewUrl", link},
			{"descriptionWarnings", checkedWarnings(warnings)}, {"shellAccess", checkedShell(shell)}}))
	}
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, titled("propose", ws.name()), []seg{{name, c.dim}})
	fmt.Println()
	if folder {
		printLines(checkRow(c, checkOK, "Draft", plain(name), seg{" · saved from " + tilde(arg) + ", " + saved, c.dim}))
		if len(read.skipped) > 0 {
			printLines(noteRow(c, checkCol, "Left out, hidden: "+strings.Join(read.skipped, ", ")))
		}
	} else {
		printLines(checkRow(c, checkOK, "Draft", plain(name), seg{" · your saved draft", c.dim}))
	}
	as := ", as a new skill"
	if out.Replaces != nil {
		as = ", as a new version of " + out.Replaces.Name
	}
	printLines(checkRow(c, checkOK, "Proposed", plain("to"), seg{" " + out.Plugin.Name, c.bold}, plain(as+ws.in())))
	printLines(reviewRow(c, out.Review))
	printLines(warningRows(c, checkedWarnings(warnings), checkedShell(shell)))
	fmt.Println()
	printLines(paragraph(2, seg{"Only a person accepts it.", c.bold}, plain(" Give them this link:")))
	printLines(paragraph(2, plain(link)))
	fmt.Println()
	printLines(paragraph(2, seg{"Run `line-lx proposals` to follow it, and `line-lx withdraw " + name + "` to take it back.", c.dim}))
	return nil
}

// reviewRow is a draft's security review, as a check row: its tone's mark, and the web app's words.
func reviewRow(c painter, r *statusReview) []string {
	if r == nil {
		return checkRow(c, checkNone, "Review", seg{"not started yet", c.dim})
	}
	mark, parts := reviewSegs(r, c)
	if r.Status == "pending" {
		parts = append(parts, seg{" · the security review runs now", c.dim})
	}
	return markedRow(mark, c.bold, "Review", parts...)
}

// --- proposals, draft list ---

// acceptedKept is how long `proposals` keeps showing an accepted draft; --all shows them all.
const acceptedKept = 30 * 24 * time.Hour

func runProposals(all bool) error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	drafts, err := listDrafts(api)
	if err != nil {
		return err
	}
	out := []draftOut{}
	hidden := 0
	now := time.Now()
	for _, d := range drafts {
		o := draftJSON(api.hub, d)
		if !all && o.Status == "accepted" && now.Sub(*firstOf(decidedAt(o), o.ProposedAt, o.CreatedAt, &now)) > acceptedKept {
			hidden++
			continue
		}
		out = append(out, o)
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"drafts", out}, {"hidden", hidden}}))
	}
	renderProposals(os.Stdout, out, hidden, now, colorDepth(os.Stdout))
	return nil
}

// decidedAt is when a person decided on a draft, or nil.
func decidedAt(d draftOut) *time.Time {
	if d.Decision == nil {
		return nil
	}
	return d.Decision.At
}

// statusSeg is a draft's status for people: accepted in green, proposed in bold, a private draft dim.
func statusSeg(status string, c painter) seg {
	switch status {
	case "accepted":
		return seg{status, c.green}
	case "proposed":
		return seg{status, c.bold}
	case "draft":
		return seg{status, c.dim}
	}
	return plain(status)
}

func renderProposals(w io.Writer, drafts []draftOut, hidden int, now time.Time, c painter) {
	writeHeader(w, c, []seg{plain("Your drafts and proposals")}, counted(c, len(drafts), "draft"))
	fmt.Fprintln(w)
	lines := func(l []string) {
		for _, s := range l {
			fmt.Fprintln(w, s)
		}
	}
	if len(drafts) == 0 && hidden > 0 {
		lines(paragraph(2, plain(fmt.Sprintf("Nothing in the last 30 days: %s accepted before. `line-lx proposals --all` shows them.", plural(hidden, "draft")))))
		return
	}
	if len(drafts) == 0 {
		lines(paragraph(2, plain("No drafts yet.")))
		lines(paragraph(2, seg{"Write a skill folder (SKILL.md and its files), then run `line-lx draft save <folder>`.", c.dim}))
		return
	}
	names := 16
	for _, d := range drafts {
		names = max(names, cols(d.Name))
	}
	statusCol := 6 + names + 2
	whereCol := statusCol + 10
	for i, d := range drafts {
		if i > 0 {
			fmt.Fprintln(w)
		}
		r := new(row).at(2, c.chip("skill")).at(6, seg{d.Name, c.bold}).at(statusCol, statusSeg(d.Status, c)).at(whereCol)
		var where []seg
		switch {
		case d.Plugin == nil:
			where = []seg{{"private · saved " + ago(d.CreatedAt, now), c.dim}}
		case d.Replaces != nil:
			where = []seg{{"→ ", c.dim}, plain(d.Plugin.Name), {" · replaces " + d.Replaces.Name, c.dim}}
		default:
			where = []seg{{"→ ", c.dim}, plain(d.Plugin.Name), {" · new skill", c.dim}}
		}
		// Where it went, on at its " · " under its start when it's too long for the row.
		lines(rowStrings(dotted(r, whereCol, screenEnd(), splitDots(where))))
		if mark, parts := reviewSegs(d.Review, c); len(parts) > 0 {
			fmt.Fprintln(w, new(row).at(whereCol, append([]seg{mark, plain(" ")}, parts...)...).String())
		}
		lines(decisionRows(c, d, whereCol, now))
	}
	fmt.Fprintln(w)
	if hidden > 0 {
		lines(paragraph(2, seg{fmt.Sprintf("%s accepted over 30 days ago: `line-lx proposals --all` shows them.", plural(hidden, "draft")), c.dim}))
	}
	lines(paragraph(2, seg{"Run `line-lx draft show <name>` for a draft's text, and `line-lx withdraw <name>` to take a proposal back.", c.dim}))
}

// decisionRows say who decided and when, and their reason, quoted as theirs; or when it was proposed.
func decisionRows(c painter, d draftOut, col int, now time.Time) []string {
	switch {
	case d.Decision != nil:
		by := "by someone"
		if d.Decision.By != nil && *d.Decision.By != "" {
			by = "by " + *d.Decision.By
		}
		text := []seg{{by + ", " + ago(d.Decision.At, now), c.dim}}
		if d.Decision.Reason != nil && *d.Decision.Reason != "" {
			text = append(text, seg{":", c.dim}, plain(` "`+strings.ReplaceAll(*d.Decision.Reason, `"`, "'")+`"`))
		}
		var out []string
		for _, l := range flow(text, proseWidth()-col) {
			out = append(out, new(row).at(col, l...).String())
		}
		return out
	case d.ProposedAt != nil:
		return []string{new(row).at(col, seg{"proposed " + ago(d.ProposedAt, now), c.dim}).String()}
	}
	return nil
}

// --- draft show ---

func runDraftShow(name string) error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	found, err := findDraft(api, name)
	if err != nil {
		return err
	}
	var d apiDraft
	if err := api.do("GET", draftPath(found.ID), nil, &d); err != nil {
		return inWebApp(err, webApp(api.hub, "/drafts"))
	}
	// The list has the proposal's fields for sure; one draft may not repeat them.
	if d.Status == "" {
		d.Status, d.Plugin, d.Replaces, d.ProposedAt, d.Decision, d.Review = found.Status, found.Plugin, found.Replaces, found.ProposedAt, found.Decision, found.Review
	}
	d.ID, d.Name = found.ID, found.Name
	var files []skillFile
	_ = json.Unmarshal(d.Files, &files)
	out := draftJSON(api.hub, d)
	fileList := []fileOut{}
	for _, f := range files {
		fileList = append(fileList, fileOut{Path: f.Path, Content: f.Content})
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"draft", out}, {"content", d.Content}, {"files", fileList}, {"descriptionWarnings", checkedWarnings(d.DescriptionWarnings)}, {"shellAccess", checkedShell(d.ShellAccess)}}))
	}
	c := colorDepth(os.Stdout)
	now := time.Now()
	writeHeader(os.Stdout, c, []seg{plain("draft · " + out.Name)}, []seg{statusSeg(out.Status, c)})
	if out.Plugin == nil {
		printLines(factLines(c, "status", plain("private"), seg{" · saved " + ago(out.CreatedAt, now), c.dim}))
	} else {
		what := " · new skill"
		if out.Replaces != nil {
			what = " · replaces " + out.Replaces.Name
		}
		if out.ProposedAt != nil {
			what += " · " + ago(out.ProposedAt, now)
		}
		printLines(factLines(c, "proposed", plain("to "+out.Plugin.Name), seg{what, c.dim}))
	}
	if out.Decision != nil {
		by := ""
		if out.Decision.By != nil {
			by = " by " + *out.Decision.By
		}
		printLines(factLines(c, "decision", statusSeg(out.Status, c), plain(by), seg{", " + ago(out.Decision.At, now), c.dim}))
		if out.Decision.Reason != nil && *out.Decision.Reason != "" {
			for i, l := range flow([]seg{plain(`"` + strings.ReplaceAll(*out.Decision.Reason, `"`, "'") + `"`)}, proseWidth()-2-18) {
				if i == 0 {
					fmt.Println(factRow(c, "reason", l...).String())
				} else {
					fmt.Println(new(row).at(18, l...).String())
				}
			}
		}
	}
	if mark, parts := reviewSegs(out.Review, c); len(parts) > 0 {
		printLines(factLines(c, "review", append([]seg{mark, plain(" ")}, parts...)...))
		printLines(findingRows(c, out.Findings, 20))
	}
	printLines(fileRows(c, fileList))
	fmt.Println(factRow(c, "web app", seg{hostOf(out.URL), c.dim}).String())
	printLines(skillText(c, d.Content))
	return nil
}

// --- draft delete, withdraw ---

func runDraftDelete(name string) error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	d, err := findDraft(api, name)
	if err != nil {
		return err
	}
	if err := api.do("DELETE", draftPath(d.ID), nil, nil); err != nil {
		return inWebApp(err, webApp(api.hub, "/drafts"))
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"deleted", map[string]string{"id": d.ID, "name": d.Name}}}))
	}
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, []seg{plain("draft delete")}, []seg{{d.Name, c.dim}})
	fmt.Println()
	printLines(checkRow(c, checkOK, "Deleted", plain(d.Name), seg{" · your draft is gone", c.dim}))
	return nil
}

func runWithdraw(name string) error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	d, err := findDraft(api, name)
	if err != nil {
		return err
	}
	var after apiDraft
	if err := api.do("POST", draftPath(d.ID)+"/withdraw", nil, &after); err != nil {
		return inWebApp(err, webApp(api.hub, "/drafts"))
	}
	if after.ID == "" {
		after = d
		after.Status, after.Plugin, after.Replaces, after.ProposedAt = "draft", nil, nil, nil
	}
	after.Name = d.Name
	if jsonOut {
		return printJSON(doc(api.hub, object{{"draft", draftJSON(api.hub, after)}}))
	}
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, []seg{plain("withdraw")}, []seg{{d.Name, c.dim}})
	fmt.Println()
	from := ""
	if ref := checkedRef(d.Plugin); ref != nil {
		from = ", out of " + ref.Name + "'s queue"
	}
	printLines(checkRow(c, checkOK, "Withdrawn", plain(d.Name), seg{" · a private draft again" + from, c.dim}))
	return nil
}
