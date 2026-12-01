package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// --- The workspace: plugins, skills, reviews, people, the audit log, agents' health, unused skills. ---
//
// What the person's agent reads of the company's workspace, with the person's sign-in and their role: the hub answers
// as it answers them, and refuses a token what only a person can do (403, then the web app's link). Each command shows
// it for people, in the look of the others, or with --json as one document (guide.md).

// pluginOut is a plugin in --json.
type pluginOut struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Route         int        `json:"route"`
	Line          string     `json:"line"`
	LatestVersion *string    `json:"latestVersion"`
	PublishedAt   *time.Time `json:"publishedAt"`
	Maintainer    *string    `json:"maintainer"`
	Skills        *int       `json:"skills"`
	URL           string     `json:"url"`
}

func pluginJSON(hub string, p hubPlugin, maintainer *string, skills *int) pluginOut {
	out := pluginOut{ID: p.ID, Name: p.Name, Description: p.Description, Route: metroLines[p.line()].route, Line: p.line(),
		Maintainer: maintainer, Skills: skills, URL: webApp(hub, "/plugins/"+url.PathEscape(p.ID))}
	if p.LatestVersion != nil {
		out.LatestVersion, out.PublishedAt = &p.LatestVersion.Version, parseTime(&p.LatestVersion.PublishedAt)
	}
	return out
}

// workspaceName is the workspace the sign-in acts in, for headers. Best effort: "" without the hub's answer.
func workspaceName(api *hubClient) (slug, name string) {
	var m me
	if api.do("GET", "/api/me", nil, &m) != nil {
		return "", ""
	}
	return bounded(m.Org.Slug, 64), bounded(m.Org.Name, 100)
}

// titled is a header's title, with the workspace's name after it when the hub gave it.
func titled(title, workspace string) []seg {
	if workspace != "" {
		title += " · " + workspace
	}
	return []seg{plain(title)}
}

// counted is the number on a header's right: "4 plugins".
func counted(c painter, n int, word string) []seg {
	text := plural(n, word)
	number, rest, _ := strings.Cut(text, " ")
	return []seg{{number, c.bold}, {" " + rest, c.dim}}
}

// factRow is one fact under a header: its label, dim, then its value, as whoami's.
func factRow(c painter, label string, value ...seg) *row {
	return new(row).at(6, seg{label, c.dim}).at(18, value...)
}

// factLines is a fact whose value goes on at its " · ", under its start, when it's too long for the row.
func factLines(c painter, label string, value ...seg) []string {
	return rowStrings(dotted(new(row).at(6, seg{label, c.dim}).at(18), 18, screenEnd(), splitDots(value)))
}

// --- plugins ---

func runPlugins() error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	plugins, err := listPlugins(api)
	if err != nil {
		return err
	}
	slug, workspace := workspaceName(api)
	names := memberNames(api)
	out := make([]pluginOut, len(plugins))
	eachAtOnce(plugins, func(i int, p hubPlugin) {
		var count *int
		if skills, err := pluginSkills(api, p.ID); err == nil {
			n := len(skills)
			count = &n
		}
		out[i] = pluginJSON(api.hub, p, nameOf(names, p.CreatedBy), count)
	})
	if jsonOut {
		return printJSON(doc(api.hub, object{{"workspace", map[string]string{"slug": slug, "name": workspace}}, {"plugins", out}}))
	}
	renderPlugins(os.Stdout, out, workspace, time.Now(), colorDepth(os.Stdout))
	return nil
}

func renderPlugins(w io.Writer, plugins []pluginOut, workspace string, now time.Time, c painter) {
	writeHeader(w, c, titled("Plugins", workspace), counted(c, len(plugins), "plugin"))
	fmt.Fprintln(w)
	lines := func(l []string) {
		for _, s := range l {
			fmt.Fprintln(w, s)
		}
	}
	if len(plugins) == 0 {
		lines(paragraph(2, plain("Your workspace has no plugins yet.")))
		lines(paragraph(2, seg{"Run `line-lx plugin create <name>` to start one.", c.dim}))
		return
	}
	version := func(p pluginOut) string {
		if p.LatestVersion == nil {
			return ""
		}
		return "v" + *p.LatestVersion
	}
	skills := func(p pluginOut) string {
		if p.Skills == nil {
			return ""
		}
		return plural(*p.Skills, "skill")
	}
	var names, versions, counts int
	for _, p := range plugins {
		names, versions, counts = max(names, cols(p.Name)), max(versions, cols(version(p))), max(counts, cols(skills(p)))
	}
	vcol := 7 + max(16, names) + 2
	scol := vcol + versions + 3
	mcol := scol + counts + 2
	for i, p := range plugins {
		if i > 0 {
			fmt.Fprintln(w)
		}
		date := "not published"
		if p.PublishedAt != nil {
			date = ago(p.PublishedAt, now)
		}
		r := new(row).at(2, c.badge(p.Line, false)).at(7, seg{p.Name, c.bold})
		if v := version(p); v != "" {
			r.at(vcol, plain(v))
		}
		if s := skills(p); s != "" {
			r.at(scol, plain(s))
		}
		// The maintainer, when there's room for 8 columns of it before the date.
		if room := screenEnd() - mcol - cols(date) - 2; p.Maintainer != nil && room >= 8 {
			r.at(mcol, seg{fitWords(*p.Maintainer, room), c.dim})
		}
		fmt.Fprintln(w, r.right(screenEnd(), seg{date, c.dim}).String())
		if p.Description != "" {
			fmt.Fprintln(w, new(row).at(7, seg{fitWords(p.Description, screenEnd()-7), c.dim}).String())
		}
	}
	fmt.Fprintln(w)
	lines(paragraph(2, seg{"Run `line-lx plugin show <name>` for a plugin's skills and versions.", c.dim}))
}

// --- plugin show ---

// skillOut is a skill in --json.
type skillOut struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	Description         string               `json:"description"`
	Published           bool                 `json:"published"` // in the plugin's latest version
	Review              *statusReview        `json:"review"`    // its review in the latest version, or none
	DescriptionWarnings []descriptionWarning `json:"descriptionWarnings"`
	ShellAccess         []string             `json:"shellAccess"`
	URL                 string               `json:"url"`
}

type versionOut struct {
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	PublishedAt *time.Time `json:"publishedAt"`
	Changelog   string     `json:"changelog"`
}

// pluginView is everything `plugin show` says.
type pluginView struct {
	Schema   int          `json:"schema"`
	Hub      string       `json:"hub"`
	Plugin   pluginOut    `json:"plugin"`
	Skills   []skillOut   `json:"skills"`
	Versions []versionOut `json:"versions"`
	more     bool         // there are older versions than these
}

// versionsShown is how many versions `plugin show` gives.
const versionsShown = 10

func runPluginShow(name string) error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	p, err := findPlugin(api, name)
	if err != nil {
		return err
	}
	skills, err := pluginSkills(api, p.ID)
	if err != nil {
		return err
	}
	var versions []apiVersion
	if err := api.do("GET", "/api/plugins/"+url.PathEscape(p.ID)+"/versions?limit="+strconv.Itoa(versionsShown), nil, &versions); err != nil {
		return err
	}
	var reviews map[string]apiReview
	if len(versions) > 0 {
		if reviews, err = versionReviews(api, versions[0].ID); err != nil {
			return err
		}
	}
	count := len(skills)
	v := pluginView{Schema: outSchema, Hub: api.hub, Plugin: pluginJSON(api.hub, p, nameOf(memberNames(api), p.CreatedBy), &count),
		Skills: []skillOut{}, Versions: []versionOut{}, more: len(versions) >= versionsShown}
	for _, s := range skills {
		v.Skills = append(v.Skills, skillJSON(api.hub, p, s, versions, reviews))
	}
	for _, ver := range versions {
		if checkedVersion(&ver.Version) != nil {
			v.Versions = append(v.Versions, versionOut{ID: ver.ID, Version: ver.Version, PublishedAt: parseTime(&ver.PublishedAt), Changelog: cut(ver.Changelog, 10000)})
		}
	}
	if jsonOut {
		return printJSON(v)
	}
	renderPlugin(os.Stdout, v, time.Now(), colorDepth(os.Stdout))
	return nil
}

// skillJSON is a skill with its review in the plugin's latest version, versions[0]: "After publish" when that
// version doesn't hold it.
func skillJSON(hub string, p hubPlugin, s apiSkill, versions []apiVersion, reviews map[string]apiReview) skillOut {
	out := skillOut{ID: s.ID, Name: s.Name, Description: bounded(skillDescription(s.Content), maxDescription),
		DescriptionWarnings: checkedWarnings(s.DescriptionWarnings), ShellAccess: checkedShell(s.ShellAccess),
		URL: webApp(hub, "/plugins/"+url.PathEscape(p.ID)+"/skills/"+url.PathEscape(s.ID))}
	if len(versions) > 0 {
		out.Published = slices.ContainsFunc(versions[0].Snapshot.Skills, func(k snapshotSkill) bool { return k.Name == s.Name })
	}
	switch r, ok := reviews[s.Name]; {
	case !out.Published:
		out.Review = noReview("After publish")
	case ok:
		out.Review = reviewBadge(&r)
	default:
		out.Review = noReview("Not reviewed")
	}
	return out
}

func checkedWarnings(in []descriptionWarning) []descriptionWarning {
	out := []descriptionWarning{}
	for _, w := range in {
		if m := bounded(w.Message, 300); m != "" {
			out = append(out, descriptionWarning{Rule: bounded(w.Rule, 40), Message: m})
		}
	}
	return out
}

func checkedShell(in []string) []string {
	out := []string{}
	for _, s := range in {
		if s = bounded(s, 200); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// skillDescription is the description in a SKILL.md's frontmatter, on one line: the text of a block scalar too.
func skillDescription(content string) string {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for i, line := range lines[1:] {
		if strings.HasPrefix(line, "---") {
			return ""
		}
		v, ok := strings.CutPrefix(line, "description:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v != "" && !strings.HasPrefix(v, ">") && !strings.HasPrefix(v, "|") {
			return strings.Trim(v, `"'`)
		}
		// A block scalar, or the text on the next lines: the indented lines that follow.
		var parts []string
		for _, more := range lines[i+2:] {
			if more == "" || (more[0] != ' ' && more[0] != '\t') {
				break
			}
			parts = append(parts, strings.TrimSpace(more))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func renderPlugin(w io.Writer, v pluginView, now time.Time, c painter) {
	p := v.Plugin
	writeHeader(w, c, []seg{plain(p.Name)}, []seg{c.badge(p.Line, false), {" " + p.Line, c.dim}})
	if p.LatestVersion != nil {
		printTo(w, factLines(c, "latest", plain("v"+*p.LatestVersion), seg{" · " + ago(p.PublishedAt, now), c.dim}))
	} else {
		fmt.Fprintln(w, factRow(c, "latest", seg{"not published yet", c.dim}).String())
	}
	if p.Maintainer != nil {
		fmt.Fprintln(w, factRow(c, "maintainer", plain(*p.Maintainer)).String())
	}
	if p.Description != "" {
		for i, l := range flow([]seg{plain(p.Description)}, proseWidth()-2-18) {
			if i == 0 {
				fmt.Fprintln(w, factRow(c, "about", l...).String())
			} else {
				fmt.Fprintln(w, new(row).at(18, l...).String())
			}
		}
	}
	fmt.Fprintln(w, factRow(c, "web app", seg{hostOf(p.URL), c.dim}).String())
	fmt.Fprintln(w)

	// The skills, then the versions, each under its heading.
	end := screenEnd()
	at := 28
	for _, s := range v.Skills {
		at = max(at, 7+cols(s.Name)+2)
	}
	printTo(w, heading(c, "Skills", seg{plural(len(v.Skills), "skill"), c.dim}))
	fmt.Fprintln(w)
	if len(v.Skills) == 0 {
		fmt.Fprintln(w, new(row).at(2, seg{"No skills yet.", c.dim}).String())
	}
	for i, s := range v.Skills {
		if i > 0 {
			fmt.Fprintln(w)
		}
		r := new(row).at(2, c.chip("skill")).add(plain(" " + s.Name))
		review := reviewLines(s.Review, c, max(20, end-at))
		if len(review) > 0 {
			r.at(at, review[0]...)
		}
		fmt.Fprintln(w, r.String())
		for _, more := range review[min(1, len(review)):] {
			fmt.Fprintln(w, new(row).at(at+2, more...).String())
		}
		for _, l := range paragraph(6, seg{s.Description, c.dim}) {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintln(w)

	vw := 0
	for _, ver := range v.Versions {
		vw = max(vw, cols(ver.Version)+1)
	}
	state := plural(len(v.Versions), "version")
	if v.more {
		state = "latest " + strconv.Itoa(len(v.Versions))
	}
	if len(v.Versions) == 0 {
		state = "none"
	}
	printTo(w, heading(c, "Versions", seg{state, c.dim}))
	fmt.Fprintln(w)
	if len(v.Versions) == 0 {
		fmt.Fprintln(w, new(row).at(2, seg{"Not published yet: a person publishes it in the web app.", c.dim}).String())
	}
	for _, ver := range v.Versions {
		r := new(row).at(2, seg{"v" + ver.Version, c.bold}).at(2+vw+3, seg{ago(ver.PublishedAt, now), c.dim})
		if line := changelogLine(&ver.Changelog); line != "" {
			r.at(2+vw+18, plain(fitWords(line, max(10, end-2-vw-18))))
		}
		fmt.Fprintln(w, r.String())
	}
}

// --- plugin create ---

func runPluginCreate(name, description string) error {
	if !validName(name) {
		return badName("plugin", name)
	}
	if isBundle(name) {
		return &cliError{code: "reserved_name", message: name + " is reserved: Line-LX gives it to the plugin that brings all the others to Claude Code.", fix: fixes["reserved_name"], exit: exitUsage}
	}
	if len([]rune(description)) > 1000 || strings.ContainsRune(description, 0) {
		return &cliError{code: "invalid_description", message: "A plugin's description is at most 1,000 characters, with no NUL.", fix: "Shorten it.", exit: exitUsage}
	}
	api, err := newHubClient()
	if err != nil {
		return err
	}
	var created hubPlugin
	if err := api.do("POST", "/api/plugins", map[string]string{"name": name, "description": description}, &created); err != nil {
		return inWebApp(err, webApp(api.hub, "/plugins"))
	}
	// Its place among the workspace's plugins is its line: the newest, unless the hub says otherwise.
	created.place = -1
	if plugins, err := listPlugins(api); err == nil {
		for _, p := range plugins {
			if p.ID == created.ID {
				created.place = p.place
			}
		}
		if created.place < 0 {
			created.place = len(plugins)
		}
	}
	created.place = max(created.place, 0)
	created.Name, created.Description = name, bounded(created.Description, 1000)
	zero := 0
	p := pluginJSON(api.hub, created, nameOf(memberNames(api), created.CreatedBy), &zero)
	if jsonOut {
		return printJSON(doc(api.hub, object{{"plugin", p}}))
	}
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, []seg{plain("plugin create")}, []seg{{name, c.dim}})
	fmt.Println()
	printLines(checkRow(c, checkOK, "Created", plain(name), seg{" · you maintain it · not published yet", c.dim}))
	fmt.Println()
	printLines(paragraph(2, plain("Add skills with `line-lx propose <folder> --plugin "+name+"`. You accept them and publish in the web app:")))
	printLines(paragraph(2, seg{p.URL, c.dim}))
	return nil
}

// --- skill show ---

type fileOut struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// splitSkill reads <plugin>/<skill>.
func splitSkill(ref string) (plugin, skill string, err error) {
	plugin, skill, ok := strings.Cut(ref, "/")
	if !ok {
		return "", "", usageErrorf("give the skill as <plugin>/<skill>, such as moqa-kit/review")
	}
	if !validName(plugin) {
		return "", "", badName("plugin", plugin)
	}
	if !validName(skill) {
		return "", "", badName("skill", skill)
	}
	return plugin, skill, nil
}

func runSkillShow(ref string) error {
	pluginName, skillName, err := splitSkill(ref)
	if err != nil {
		return err
	}
	api, err := newHubClient()
	if err != nil {
		return err
	}
	p, err := findPlugin(api, pluginName)
	if err != nil {
		return err
	}
	skills, err := pluginSkills(api, p.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(skills, func(s apiSkill) bool { return s.Name == skillName })
	if i < 0 {
		return &cliError{code: "not_found", message: pluginName + " has no skill named " + skillName + ".",
			fix: "Run `line-lx plugin show " + pluginName + "` for its skills. A skill moved in from a draft shows once it is published.", exit: exitFailed}
	}
	s := skills[i]
	var versions []apiVersion
	if err := api.do("GET", "/api/plugins/"+url.PathEscape(p.ID)+"/versions?limit=1", nil, &versions); err != nil {
		return err
	}
	var reviews map[string]apiReview
	if len(versions) > 0 {
		if reviews, err = versionReviews(api, versions[0].ID); err != nil {
			return err
		}
	}
	out := skillJSON(api.hub, p, s, versions, reviews)
	files := []fileOut{}
	for _, f := range s.Files {
		files = append(files, fileOut{Path: f.Path, Content: f.Content})
	}
	editor := nameOf(memberNames(api), s.UpdatedBy)
	if jsonOut {
		return printJSON(doc(api.hub, object{{"plugin", map[string]string{"id": p.ID, "name": p.Name}}, {"skill", map[string]any{"id": out.ID, "name": out.Name, "description": out.Description, "content": s.Content, "files": files,
			"published": out.Published, "review": out.Review, "descriptionWarnings": out.DescriptionWarnings, "shellAccess": out.ShellAccess,
			"updatedAt": parseTime(&s.UpdatedAt), "updatedBy": editor, "url": out.URL}}}))
	}
	c := colorDepth(os.Stdout)
	now := time.Now()
	var right []seg
	if mark, parts := reviewSegs(out.Review, c); len(parts) > 0 {
		right = append([]seg{mark, plain(" ")}, parts...)
	}
	writeHeader(os.Stdout, c, []seg{plain(p.Name + " / " + s.Name)}, right)
	where := seg{"not in a published version yet", c.dim}
	if out.Published && len(versions) > 0 {
		where = plain("in v" + clean(versions[0].Version))
	}
	edited := " · edited " + when(s.UpdatedAt, now)
	if editor != nil {
		edited += " by " + *editor
	}
	printLines(factLines(c, "version", where, seg{edited, c.dim}))
	printLines(fileRows(c, files))
	fmt.Println(factRow(c, "web app", seg{hostOf(out.URL), c.dim}).String())
	printLines(skillText(c, s.Content))
	return nil
}

// reviewSegs is a review's mark and its parts on one line, for a header: "✓", "No findings".
func reviewSegs(r *statusReview, c painter) (seg, []seg) {
	if r == nil {
		return seg{}, nil
	}
	mark, parts := reviewParts(r, c)
	var out []seg
	for i, p := range parts {
		if i > 0 {
			out = append(out, seg{" · ", p.paint})
		}
		out = append(out, p)
	}
	return mark, out
}

// fileRows lists a skill's files under its facts, one a line, with their size.
func fileRows(c painter, files []fileOut) []string {
	if len(files) == 0 {
		return []string{factRow(c, "files", seg{"SKILL.md only", c.dim}).String()}
	}
	var out []string
	for i, f := range files {
		r := new(row).at(18, plain(clean(f.Path)))
		if i == 0 {
			r = factRow(c, "files", plain(clean(f.Path)))
		}
		out = append(out, r.right(screenEnd(), seg{size(len(f.Content)), c.dim}).String())
	}
	return out
}

// skillText is a SKILL.md for people: its size, then its lines, numbered, a long one wrapped under its number.
func skillText(c painter, content string) []string {
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	out := []string{"", new(row).at(2, seg{"SKILL.md", c.bold}).right(screenEnd(), seg{plural(len(lines), "line") + " · " + size(len(content)), c.dim}).String(), ""}
	for i, line := range lines {
		text := clean(strings.ReplaceAll(line, "\t", "    "))
		gutter := fmt.Sprintf("%4d │ ", i+1)
		for j, part := range chop(text, proseWidth()-2-cols(gutter)) {
			if j > 0 {
				gutter = "     │ "
			}
			out = append(out, new(row).at(2, seg{gutter, c.dim}).add(plain(part)).String())
		}
	}
	return out
}

// chop cuts s into pieces of at most n columns, after a space when there's one in the piece, else inside a word; ""
// is one empty piece.
func chop(s string, n int) []string {
	var out []string
	for cols(s) > n {
		end, used, space := 0, 0, -1
		for i, r := range s {
			if used+runeCols(r) > n {
				break
			}
			used += runeCols(r)
			end = i + len(string(r))
			if r == ' ' && i > 0 {
				space = end
			}
		}
		if space > 0 {
			end = space
		}
		out, s = append(out, s[:end]), s[end:]
	}
	return append(out, s)
}

// --- reviews ---

type reviewOut struct {
	Skill       string        `json:"skill"`
	Status      string        `json:"status"`
	Verdict     *string       `json:"verdict"`
	Label       string        `json:"label"`
	Tone        string        `json:"tone"`
	Counts      reviewCounts  `json:"counts"`
	Judge       bool          `json:"judge"`
	Incomplete  []string      `json:"incomplete"`
	CarriedFrom *string       `json:"carriedFrom"`
	Checks      []reviewCheck `json:"checks"`
	Findings    []findingOut  `json:"findings"`
}

type findingOut struct {
	Severity    string  `json:"severity"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Category    string  `json:"category"`
	Source      string  `json:"source"`
	File        *string `json:"file"`
	Line        *int    `json:"line"`
	Remediation *string `json:"remediation"`
	Gate        bool    `json:"gate"`
}

var severities = []string{"critical", "high", "medium", "low", "info"}

func runReviews(name, version string) error {
	if version != "" && checkedVersion(&version) == nil {
		return usageErrorf("--version takes a version, such as 1.2.0")
	}
	version = strings.TrimPrefix(version, "v")
	api, err := newHubClient()
	if err != nil {
		return err
	}
	p, err := findPlugin(api, name)
	if err != nil {
		return err
	}
	var ver *latestVersion
	switch {
	case version == "" && p.LatestVersion != nil:
		ver = p.LatestVersion
	case version != "":
		if ver, err = findVersion(api, p.ID, version); err != nil {
			return err
		}
	}
	if ver == nil {
		return &cliError{code: "not_published", message: name + " has no published version yet: a skill is reviewed when it is published.",
			fix: "A person publishes it in the web app.", url: webApp(api.hub, "/plugins/"+url.PathEscape(p.ID)), exit: exitFailed}
	}
	reviews, err := versionReviews(api, ver.ID)
	if err != nil {
		return err
	}
	out := []reviewOut{}
	for _, skill := range sortedKeys(reviews) {
		out = append(out, reviewJSON(reviews[skill]))
	}
	// No review: say why when it's the hub's, which runs no scanner. null when it doesn't say.
	var checks *bool
	if len(out) == 0 {
		var settings struct {
			Available *bool `json:"available"`
		}
		if api.do("GET", "/api/review-settings", nil, &settings) == nil {
			checks = settings.Available
		}
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"plugin", map[string]string{"id": p.ID, "name": p.Name}}, {"version", map[string]any{"id": ver.ID, "version": ver.Version, "publishedAt": parseTime(&ver.PublishedAt)}}, {"reviews", out}, {"checksAvailable", checks}}))
	}
	renderReviews(os.Stdout, p.Name, *ver, out, checks != nil && !*checks, time.Now(), colorDepth(os.Stdout))
	return nil
}

// findVersion looks for a plugin's version by its number, a page at a time.
func findVersion(api *hubClient, pluginID, version string) (*latestVersion, error) {
	before := ""
	for range 20 {
		var page []apiVersion
		path := "/api/plugins/" + url.PathEscape(pluginID) + "/versions?limit=200"
		if before != "" {
			path += "&before=" + url.QueryEscape(before)
		}
		if err := api.do("GET", path, nil, &page); err != nil {
			return nil, err
		}
		for _, v := range page {
			if v.Version == version {
				return &latestVersion{ID: v.ID, Version: v.Version, PublishedAt: v.PublishedAt}, nil
			}
		}
		if len(page) < 200 || page[len(page)-1].PublishedAt == before {
			break
		}
		before = page[len(page)-1].PublishedAt
	}
	return nil, &cliError{code: "not_found", message: "No version " + version + " of this plugin.", fix: "Run `line-lx plugin show <plugin>` for its versions.", exit: exitFailed}
}

func reviewJSON(r apiReview) reviewOut {
	badge := reviewBadge(&r)
	out := reviewOut{Skill: r.Skill, Status: r.Status, Verdict: r.Verdict, Judge: r.Judge, Incomplete: []string{}, Checks: []reviewCheck{}, Findings: []findingOut{}}
	if badge != nil {
		out.Label, out.Tone, out.Counts = badge.Label, badge.Tone, badge.Counts
	}
	for _, line := range r.Incomplete {
		out.Incomplete = append(out.Incomplete, bounded(line, 300))
	}
	if r.CarriedFrom != nil {
		out.CarriedFrom = checkedVersion(&r.CarriedFrom.Version)
	}
	for _, k := range r.Checks {
		k.Source, k.Status = bounded(k.Source, 20), bounded(k.Status, 20)
		if k.Reason != nil {
			reason := bounded(*k.Reason, 300)
			k.Reason = &reason
		}
		out.Checks = append(out.Checks, k)
	}
	out.Findings = findingsOf(r.Findings)
	return out
}

// findingsOf checks a review's findings, the ones that weigh most first.
func findingsOf(in []apiFinding) []findingOut {
	out := []findingOut{}
	for _, f := range in {
		if !slices.Contains(severities, f.Severity) {
			continue
		}
		out = append(out, findingOut{Severity: f.Severity, Title: bounded(f.Title, 200), Description: bounded(f.Description, 1000),
			Category: bounded(f.Category, 60), Source: bounded(f.Source, 20), File: boundedPtr(f.File, 300), Line: f.Line,
			Remediation: boundedPtr(f.Remediation, 500), Gate: f.Gate})
	}
	slices.SortStableFunc(out, func(a, b findingOut) int {
		return slices.Index(severities, a.Severity) - slices.Index(severities, b.Severity)
	})
	return out
}

func boundedPtr(s *string, n int) *string {
	if s == nil {
		return nil
	}
	b := bounded(*s, n)
	return &b
}

// sourceNames are the review's checks, as people read them.
var sourceNames = map[string]string{"cisco": "Cisco's skill-scanner", "metro": "Line-LX's checks", "gitleaks": "the secret scan", "judge": "the AI judge"}

// sourceShort names a finding's check under it.
var sourceShort = map[string]string{"cisco": "Cisco", "metro": "Line-LX", "gitleaks": "gitleaks", "judge": "AI judge"}

// findingsShown is how many findings a skill shows for people; --json has them all.
const findingsShown = 8

func renderReviews(w io.Writer, plugin string, ver latestVersion, reviews []reviewOut, checksOff bool, now time.Time, c painter) {
	writeHeader(w, c, []seg{plain("Reviews · " + plugin + " v" + clean(ver.Version))}, []seg{{when(ver.PublishedAt, now), c.dim}})
	fmt.Fprintln(w)
	at := 26
	for _, r := range reviews {
		at = max(at, 6+cols(r.Skill)+2)
	}
	ran := map[string]bool{}
	judged := false
	for i, r := range reviews {
		if i > 0 {
			fmt.Fprintln(w)
		}
		head := new(row).at(2, c.chip("skill")).add(plain(" " + r.Skill))
		if r.Label != "" {
			mark, parts := reviewSegs(&statusReview{Label: r.Label, Tone: r.Tone, Counts: r.Counts}, c)
			head.at(at, append([]seg{mark, plain(" ")}, parts...)...)
		}
		fmt.Fprintln(w, head.String())
		for _, l := range findingRows(c, r.Findings, at+2) {
			fmt.Fprintln(w, l)
		}
		for _, k := range r.Checks {
			if k.Status == "ran" || k.Status == "partial" {
				ran[k.Source] = true
			}
		}
		judged = judged || r.Judge
	}
	if len(reviews) == 0 {
		why := "No review for this version."
		if checksOff {
			why = checksOffText + ": no skill is reviewed. An admin sets up the scanner, in the web app's Settings."
		}
		for _, l := range paragraph(2, plain(why)) {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintln(w)
	var checks []string
	for _, s := range []string{"cisco", "metro", "gitleaks", "judge"} {
		if ran[s] {
			checks = append(checks, sourceNames[s])
		}
	}
	text := ""
	if len(checks) > 0 {
		text = "Checks: " + strings.Join(checks, ", ") + ". "
	}
	if !judged && len(reviews) > 0 {
		text += "The AI judge didn't run: no check read what the skills ask the agent to do."
	}
	for _, l := range paragraph(2, seg{strings.TrimSpace(text), c.dim}) {
		fmt.Fprintln(w, l)
	}
	for _, l := range paragraph(2, seg{"Run `line-lx reviews " + plugin + " --version <version>` for another version.", c.dim}) {
		fmt.Fprintln(w, l)
	}
}

// findingRows are a review's findings for people, from column at: each one's severity and title, then where it is and
// what found it. The first findingsShown; --json has them all.
func findingRows(c painter, findings []findingOut, at int) []string {
	var out []string
	// The title starts after the longest severity shown, and two spaces: "CRITICAL" is 8 columns.
	title := at
	for _, f := range findings[:min(len(findings), findingsShown)] {
		title = max(title, at+cols(f.Severity)+2)
	}
	for j, f := range findings {
		if j == findingsShown {
			out = append(out, new(row).at(at, seg{fmt.Sprintf("… and %d more: --json has them all.", len(findings)-j), c.dim}).String())
			break
		}
		sev := seg{strings.ToUpper(f.Severity), nil}
		switch {
		case f.Gate:
			sev.paint = c.red
		case f.Severity == "critical" || f.Severity == "high" || f.Severity == "medium":
			sev.paint = c.bold
		}
		out = append(out, new(row).at(at, sev).at(title, plain(fitWords(f.Title, screenEnd()-title))).String())
		var where []string
		if f.File != nil {
			loc := *f.File
			if f.Line != nil {
				loc += ":" + strconv.Itoa(*f.Line)
			}
			where = append(where, loc)
		}
		where = append(where, f.Category, sourceShort[f.Source])
		if f.Gate {
			where = append(where, "blocks a publish")
		}
		out = append(out, paragraph(title, seg{strings.Join(slices.DeleteFunc(where, func(s string) bool { return s == "" }), " · "), c.dim})...)
	}
	return out
}

// --- members ---

type memberOut struct {
	Name         string     `json:"name"`
	Email        string     `json:"email"`
	Role         string     `json:"role"`
	JoinedAt     *time.Time `json:"joinedAt"`
	LastSignInAt *time.Time `json:"lastSignInAt"`
}

func runMembers() error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	var all []member
	if err := api.do("GET", "/api/members", nil, &all); err != nil {
		return inWebApp(err, webApp(api.hub, "/settings/people"))
	}
	out := []memberOut{}
	for _, m := range all {
		out = append(out, memberOut{Name: bounded(m.Name, 100), Email: bounded(m.Email, 200), Role: bounded(m.Role, 20),
			JoinedAt: parseTime(&m.JoinedAt), LastSignInAt: parseTime(m.LastSignInAt)})
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"members", out}}))
	}
	_, workspace := workspaceName(api)
	c := colorDepth(os.Stdout)
	now := time.Now()
	writeHeader(os.Stdout, c, titled("People", workspace), counted(c, len(out), "person"))
	fmt.Println()
	names, roles := 18, 7
	for _, m := range out {
		names, roles = max(names, cols(m.Name)), max(roles, cols(m.Role))
	}
	for _, m := range out {
		last := "signed out"
		if m.LastSignInAt != nil {
			last = "signed in " + ago(m.LastSignInAt, now)
		}
		email := 2 + names + 2 + roles + 2
		r := new(row).at(2, seg{m.Name, c.bold}).at(2+names+2, plain(m.Role))
		// The email, when there's room for 8 columns of it before the last sign-in.
		if room := screenEnd() - email - cols(last) - 2; room >= 8 {
			r.at(email, seg{fit(m.Email, room), c.dim})
		}
		fmt.Println(r.right(screenEnd(), seg{last, c.dim}).String())
	}
	fmt.Println()
	printLines(paragraph(2, seg{"Invite people and change roles in the web app: " + webApp(api.hub, "/settings/people"), c.dim}))
	return nil
}

// --- audit ---

type auditEntry struct {
	ID            string          `json:"id"`
	Action        string          `json:"action"`
	ResourceType  string          `json:"resourceType"`
	ResourceID    *string         `json:"resourceId"`
	Details       json.RawMessage `json:"details"`
	ActorName     *string         `json:"actorName"`
	ActorEmail    *string         `json:"actorEmail"`
	ActorVia      string          `json:"actorVia"`
	ActorClientID *string         `json:"actorClientId"`
	ActorClient   *string         `json:"actorClientName"` // the name its OAuth client registered with, such as "line-lx on mac-mini": unverified
	CreatedAt     string          `json:"createdAt"`
}

func runAudit(limit int, before string) error {
	if limit < 1 || limit > 200 {
		return usageErrorf("--limit takes 1 to 200")
	}
	if before != "" && parseTime(&before) == nil {
		return usageErrorf("--before takes an ISO time, such as 2026-11-18T09:12:03.000Z")
	}
	api, err := newHubClient()
	if err != nil {
		return err
	}
	path := "/api/audit?limit=" + strconv.Itoa(limit)
	if before != "" {
		path += "&before=" + url.QueryEscape(before)
	}
	var entries []auditEntry
	if err := api.do("GET", path, nil, &entries); err != nil {
		return inWebApp(err, webApp(api.hub, "/settings/audit"))
	}
	var next *string // the last entry's time, as --before takes it: a time, never the hub's text as is
	if len(entries) >= limit {
		if t := parseTime(&entries[len(entries)-1].CreatedAt); t != nil {
			at := t.Format("2006-01-02T15:04:05.000Z07:00")
			next = &at
		}
	}
	if jsonOut {
		out := []map[string]any{}
		for _, e := range entries {
			var actor map[string]*string
			if e.ActorName != nil || e.ActorEmail != nil {
				actor = map[string]*string{"name": boundedPtr(e.ActorName, 100), "email": boundedPtr(e.ActorEmail, 200)}
			}
			details := e.Details
			if len(details) == 0 {
				details = json.RawMessage("{}")
			}
			out = append(out, map[string]any{"id": e.ID, "action": bounded(e.Action, 60), "resourceType": bounded(e.ResourceType, 40),
				"resourceId": boundedPtr(e.ResourceID, 100), "actor": actor, "via": via(e), "details": details, "createdAt": parseTime(&e.CreatedAt)})
		}
		return printJSON(doc(api.hub, object{{"entries", out}, {"next", next}}))
	}
	_, workspace := workspaceName(api)
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, titled("Audit log", workspace), counted(c, len(entries), "entry"))
	fmt.Println()
	if len(entries) == 0 {
		printLines(paragraph(2, plain("Nothing in the audit log yet.")))
	}
	// The details start after the longest action, on its row when they fit before the end, else under the action.
	const act = 33
	details := act
	for _, e := range entries {
		details = max(details, act+cols(bounded(e.Action, 60))+2)
	}
	for _, e := range entries {
		r := new(row)
		if t := parseTime(&e.CreatedAt); t != nil {
			r.at(2, seg{t.Local().Format("2 Jan 15:04"), c.dim})
		}
		who := "someone gone"
		if e.ActorName != nil {
			who = bounded(*e.ActorName, 100)
		}
		r.at(16, plain(fit(who, 15))).at(act, seg{bounded(e.Action, 60), c.bold})
		what := auditSummary(e.Details)
		if v := via(e); v != "web app" {
			what = strings.TrimPrefix(what+" · via "+v, " · ")
		}
		if what != "" && details+cols(what) <= screenEnd() {
			r.at(details, seg{what, c.dim})
			what = ""
		}
		fmt.Println(r.String())
		for _, l := range flow([]seg{{what, c.dim}}, screenEnd()-act) {
			fmt.Println(new(row).at(act, l...).String())
		}
	}
	if next != nil {
		fmt.Println()
		printLines(paragraph(2, seg{"Older: line-lx audit --before " + *next, c.dim}))
	}
	return nil
}

// via is how an entry's actor came in: the web app, or through an agent, by its client's name when the hub gives it.
func via(e auditEntry) string {
	switch {
	case e.ActorVia != "token":
		return "web app"
	case e.ActorClient != nil && bounded(*e.ActorClient, 60) != "":
		return bounded(*e.ActorClient, 60)
	case e.ActorClientID != nil && *e.ActorClientID == "metro-lx-mcp":
		return "MCP"
	}
	return "line-lx"
}

// auditSummary is an entry's details in a few words: the names, versions, roles and targets it holds.
func auditSummary(raw json.RawMessage) string {
	var details map[string]any
	if json.Unmarshal(raw, &details) != nil {
		return ""
	}
	var parts []string
	for _, key := range []string{"name", "plugin", "skill", "version", "email", "role", "target", "count"} {
		switch v := details[key].(type) {
		case string:
			parts = append(parts, bounded(v, 80))
		case float64:
			parts = append(parts, strconv.FormatFloat(v, 'f', -1, 64))
		}
	}
	if details["fromDraft"] != nil {
		parts = append(parts, "from a draft")
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

// --- health ---

type healthDoc struct {
	Everyone bool           `json:"everyone"`
	People   []healthPerson `json:"people"`
}

type healthPerson struct {
	Name   string `json:"name"`
	SignIn string `json:"signIn"` // live, old, ended or none
	LineLx *struct {
		Version string  `json:"version"`
		SeenAt  *string `json:"seenAt"`
	} `json:"lineLx"`
	Agents []struct {
		Target          string  `json:"target"`
		Connected       bool    `json:"connected"`
		LastFetchedAt   *string `json:"lastFetchedAt"`
		Current         *bool   `json:"current"`
		LastDeliveredAt *string `json:"lastDeliveredAt"`
		Behind          []struct {
			Name             string `json:"name"`
			DeliveredVersion string `json:"deliveredVersion"`
			LatestVersion    string `json:"latestVersion"`
		} `json:"behind"`
		Missing []string `json:"missing"`
	} `json:"agents"`
	Issues []struct {
		Code    string   `json:"code"`
		Target  *string  `json:"target"`
		Plugins []string `json:"plugins"`
		Since   *string  `json:"since"`
	} `json:"issues"`
}

func runHealth() error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	var health healthDoc
	if err := api.do("GET", "/api/agents/health", nil, &health); err != nil {
		return inWebApp(err, webApp(api.hub, "/deliveries/agents"))
	}
	for i := range health.People {
		p := &health.People[i]
		p.Name, p.SignIn = bounded(p.Name, 100), bounded(p.SignIn, 20)
		if p.LineLx != nil {
			p.LineLx.Version = bounded(p.LineLx.Version, 40)
		}
	}
	if jsonOut {
		return printJSON(doc(api.hub, object{{"everyone", health.Everyone}, {"people", health.People}}))
	}
	_, workspace := workspaceName(api)
	c := colorDepth(os.Stdout)
	writeHeader(os.Stdout, c, titled("Agents' health", workspace), counted(c, len(health.People), "person"))
	fmt.Println()
	col := checkCol
	for _, p := range health.People {
		col = max(col, 5+cols(p.Name)+2)
	}
	for _, p := range health.People {
		printLines(healthRows(c, p, col))
	}
	fmt.Println()
	printLines(paragraph(2, seg{"The hub can't see a machine: `line-lx doctor` checks this one.", c.dim}))
	return nil
}

// healthRows is one person: a check row with their line-lx and their agents, then each issue under it.
func healthRows(c painter, p healthPerson, col int) []string {
	behind := map[string][]string{}
	var connected []string
	for _, a := range p.Agents {
		if a.Connected {
			connected = append(connected, agentName(bounded(a.Target, 40)))
		}
		for _, b := range a.Behind {
			behind[a.Target] = append(behind[a.Target], fmt.Sprintf("%s: %s v%s, latest v%s", agentName(bounded(a.Target, 40)), bounded(b.Name, 64), bounded(b.DeliveredVersion, 64), bounded(b.LatestVersion, 64)))
		}
	}
	var issues []string
	signIn := ""
	for _, i := range p.Issues {
		i.Plugins = slices.DeleteFunc(slices.Clone(i.Plugins), func(n string) bool { return !validName(n) })
		agent := ""
		if i.Target != nil {
			agent = agentName(bounded(*i.Target, 40))
		}
		switch i.Code {
		case "sign_in_old":
			signIn = "signed in with a line-lx before 0.2.0: nothing reaches their agents"
		case "sign_in_ended":
			signIn = "their line-lx sign-in ended: nothing reaches their agents"
		case "not_fetching":
			issues = append(issues, agent+" hasn't fetched for a day since a publish")
		case "not_installing":
			issues = append(issues, agent+" fetched, but didn't install "+names(i.Plugins))
		case "behind":
			if i.Target != nil && len(behind[*i.Target]) > 0 {
				issues = append(issues, behind[*i.Target]...)
			} else {
				issues = append(issues, agent+" is behind: "+names(i.Plugins))
			}
		default:
			issues = append(issues, bounded(i.Code, 40))
		}
	}
	mark, detail := checkOK, []seg{}
	switch {
	case signIn != "":
		return markedRowAt(c.mark(checkFail), c.bold, p.Name, col, plain(signIn))
	case p.SignIn == "none" && len(connected) == 0:
		return markedRowAt(c.mark(checkNone), c.bold, p.Name, col, seg{"no line-lx sign-in yet", c.dim})
	case len(issues) > 0:
		mark = checkWarn
	}
	if p.LineLx != nil && p.LineLx.Version != "" {
		detail = append(detail, plain("line-lx "+p.LineLx.Version))
	} else {
		detail = append(detail, seg{"no line-lx seen", c.dim})
	}
	if len(connected) > 0 {
		state := " · " + strings.Join(connected, ", ")
		if len(issues) == 0 {
			state += " up to date"
		}
		detail = append(detail, seg{state, c.dim})
	}
	out := markedRowAt(c.mark(mark), c.bold, p.Name, col, detail...)
	for _, i := range issues {
		out = append(out, noteRow(c, col, i)...)
	}
	return out
}

// markedRowAt is a check row whose detail starts at col, so the rows of people with long names line up.
func markedRowAt(mark seg, paint func(string) string, label string, col int, detail ...seg) []string {
	head := new(row).at(2, mark).at(5, seg{label, paint})
	lines := flow(detail, proseWidth()-col)
	if len(lines) == 0 {
		return []string{head.String()}
	}
	out := []string{head.at(col, lines[0]...).String()}
	for _, l := range lines[1:] {
		out = append(out, new(row).at(col, l...).String())
	}
	return out
}

// --- unused ---

type unusedDoc struct {
	Known  bool    `json:"known"`
	Reason *string `json:"reason"`
	Since  string  `json:"since"`
	Days   int     `json:"days"`
	Skills []struct {
		PluginID            string               `json:"pluginId"`
		Plugin              string               `json:"plugin"`
		Skill               string               `json:"skill"`
		SkillID             *string              `json:"skillId"`
		Description         string               `json:"description"`
		PublishedSince      string               `json:"publishedSince"`
		DescriptionWarnings []descriptionWarning `json:"descriptionWarnings"`
	} `json:"skills"`
	TooNew int `json:"tooNew"`
	TooFew int `json:"tooFew"`
}

func runUnused() error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	var unused unusedDoc
	if err := api.do("GET", "/api/usage/unused-skills", nil, &unused); err != nil {
		return inWebApp(err, webApp(api.hub, "/usage"))
	}
	type skillOut struct {
		Plugin              string               `json:"plugin"`
		Skill               string               `json:"skill"`
		Description         string               `json:"description"`
		PublishedSince      *time.Time           `json:"publishedSince"`
		DescriptionWarnings []descriptionWarning `json:"descriptionWarnings"`
		URL                 string               `json:"url"`
	}
	skills := []skillOut{}
	for _, s := range unused.Skills {
		if !validName(s.Plugin) || !validName(s.Skill) {
			continue
		}
		link := webApp(api.hub, "/plugins/"+url.PathEscape(s.PluginID))
		if s.SkillID != nil {
			link += "/skills/" + url.PathEscape(*s.SkillID)
		}
		skills = append(skills, skillOut{Plugin: s.Plugin, Skill: s.Skill, Description: bounded(s.Description, maxDescription),
			PublishedSince: parseTime(&s.PublishedSince), DescriptionWarnings: checkedWarnings(s.DescriptionWarnings), URL: link})
	}
	var since *string
	if isoDay.MatchString(unused.Since) {
		since = &unused.Since
	}
	reason := boundedPtr(unused.Reason, 300)
	if jsonOut {
		return printJSON(doc(api.hub, object{{"known", unused.Known}, {"reason", reason}, {"since", since}, {"days", unused.Days}, {"skills", skills}, {"tooNew", unused.TooNew}, {"tooFew", unused.TooFew}}))
	}
	c := colorDepth(os.Stdout)
	now := time.Now()
	writeHeader(os.Stdout, c, []seg{plain(fmt.Sprintf("Skills that didn't run · %d days", unused.Days))}, counted(c, len(skills), "skill"))
	fmt.Println()
	if !unused.Known {
		why := "The hub can't tell which skills didn't run while agent reporting is off."
		if reason != nil && *reason != "" {
			why = *reason
		}
		printLines(paragraph(2, plain(why)))
		return nil
	}
	if len(skills) == 0 {
		printLines(paragraph(2, plain("Every skill you may edit ran in the period.")))
	}
	for i, s := range skills {
		if i > 0 {
			fmt.Println()
		}
		fmt.Println(new(row).at(2, c.chip("skill")).add(plain(" "), seg{s.Plugin, c.bold}, seg{" / ", c.dim}, seg{s.Skill, c.bold}).
			right(screenEnd(), seg{"since " + ago(s.PublishedSince, now), c.dim}).String())
		if len(s.DescriptionWarnings) == 0 {
			fmt.Println(new(row).at(6, seg{"No warning on its description.", c.dim}).String())
		}
		for _, w := range s.DescriptionWarnings {
			printLines(paragraph(6, c.mark(checkWarn), plain(" "+w.Message)))
		}
	}
	var notes []string
	if unused.TooNew > 0 {
		notes = append(notes, plural(unused.TooNew, "skill")+" too new to tell.")
	}
	if unused.TooFew > 0 {
		notes = append(notes, plural(unused.TooFew, "skill")+" left out: fewer than 5 people have its plugin.")
	}
	if len(notes) > 0 {
		fmt.Println()
		printLines(paragraph(2, seg{strings.Join(notes, " "), c.dim}))
	}
	return nil
}
