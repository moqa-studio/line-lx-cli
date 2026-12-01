package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const claudeTarget = "claude-code"

var errNoAgent = errors.New("No agent found on this machine (looked for ~/.codex, ~/.pi/agent, and ~/.claude or `claude` on PATH).")

// agentResult is what a sync did for one agent.
type agentResult struct {
	name, where                string
	delivered, current, failed int
	removed                    int              // plugins line-lx took out of the agent
	changes                    []pluginChange   // Codex and pi: what changed, plugin by plugin
	claude                     *claudeConnected // Claude Code: what connecting it did
	outdated                   string           // Claude Code: its version, when it's older than minClaudeVersion
	skipped                    string           // why the agent got nothing, when sync skipped it
	err                        string           // why the agent failed as a whole
	agentSkill                 string           // Codex and pi: the use-line-lx skill, added, updated, current or failed
}

// pluginChange is one plugin line-lx wrote to an agent, or took out of it.
type pluginChange struct {
	name, version string
	from          string // the version it replaced; "" when the agent didn't have it
	action        string // added, updated, removed or failed
	detail        string // why it failed, or what the agent couldn't take
}

func runSync() error {
	api, err := newHubClient()
	if err != nil {
		return err
	}
	if jsonOut {
		results, reportErr, err := syncTo(api, io.Discard)
		if results == nil {
			return err // nothing was synced: no agent, no sign-in, no answer from the hub
		}
		if perr := printJSON(syncJSON(api.hub, results, reportErr)); perr != nil {
			return perr
		}
		return err // errSilent when an agent failed: the JSON says which
	}
	// The workspace's name, for the header: without it, the header has none.
	title := []seg{plain("sync")}
	var m me
	if api.do("GET", "/api/me", nil, &m) == nil && clean(m.Org.Name) != "" {
		title = []seg{plain("sync · " + clean(m.Org.Name))}
	}
	writeHeader(os.Stdout, colorDepth(os.Stdout), title, nil)
	fmt.Println()
	_, err = syncAll(api)
	return err
}

// syncAll connects Claude Code to the hub, which then gets the plugins by itself, writes the hub's plugins to Codex
// and pi, and reports each delivery to the hub. It prints a row per agent as it goes, with a spinner on a terminal. It
// returns errNoAgent when there's no agent, and errSilent when a target failed (the details are printed).
func syncAll(api *hubClient) ([]*agentResult, error) {
	results, _, err := syncTo(api, os.Stdout)
	return results, err
}

// syncTo is syncAll, printing to w (io.Discard for --json), and saying why reporting the deliveries failed.
func syncTo(api *hubClient, w io.Writer) (results []*agentResult, reportErr, err error) {
	start := time.Now()
	c := noColor
	if w == os.Stdout {
		c = colorDepth(os.Stdout)
	}
	print := func(lines []string) {
		for _, l := range lines {
			fmt.Fprintln(w, l)
		}
	}
	unlock, err := syncLock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	rels, err := api.releases()
	if err != nil {
		return nil, nil, err
	}
	if len(rels) == 0 {
		print(paragraph(2, seg{"Your workspace has no published plugins yet.", c.dim}))
		fmt.Fprintln(w)
	}
	// The plugins' lines, for their badges: a hub that doesn't say leaves them out.
	lines := askInstalled(api).lines

	var failed int
	show := func(res *agentResult) {
		results = append(results, res)
		failed += res.failed
		print(syncRows(res, lines, c))
	}
	away := func(target string) { print(checkRow(c, checkNone, agentName(target), seg{"not found", c.dim})) }

	// Claude Code: line-lx writes no plugin, it connects Claude Code to the hub. Nothing is reported to the
	// hub: Claude Code fetches the plugins itself.
	if claudeDetected() {
		s := spin(w, c, c != noColor, agentName(claudeTarget))
		s.say("connecting to the hub")
		res := &agentResult{name: claudeTarget}
		done, err := claudeConnect(api, rels)
		switch {
		case claudeSkipped(err):
			res.skipped = err.Error()
		case err != nil:
			res.err, res.failed = err.Error(), 1
		default:
			res.claude, res.outdated = &done, done.outdated
		}
		s.stop()
		show(res)
	} else {
		away(claudeTarget)
	}

	inHub := map[string]bool{}
	for _, r := range rels {
		inHub[r.name] = true
	}
	home, _ := os.UserHomeDir()
	for _, t := range fileTargets() {
		if !t.detected() {
			away(t.name)
			continue
		}
		res := &agentResult{name: t.name, where: t.dir}
		s := spin(w, c, c != noColor, agentName(t.name))
		if err := t.sweepStaging(); err != nil { // leftovers of an interrupted sync
			res.err, res.failed = err.Error(), 1
			s.stop()
			show(res)
			continue
		}
		stamps := t.stamps()
		for _, r := range rels {
			if r.name == bundlePlugin { // line-lx's own skill: an older hub's plugin of that name stays out
				continue
			}
			before, had := stamps[r.name]
			if had && before.Hub == api.hub && before.VersionID == r.version.ID {
				res.current++
				continue
			}
			s.say("writing " + clean(r.name) + " v" + clean(r.version.Version))
			unsupported, werr := t.write(api.hub, r)
			ch := pluginChange{name: clean(r.name), version: clean(r.version.Version), action: "added"}
			if had && before.Hub == api.hub {
				ch.action, ch.from = "updated", clean(before.Version)
			}
			status, errMsg := "delivered", ""
			switch {
			case werr != nil:
				// The hub gets paths relative to the home folder, not this machine's layout.
				errMsg = werr.Error()
				if home != "" {
					errMsg = strings.ReplaceAll(errMsg, home, "~")
				}
				status, ch.action, ch.detail = "failed", "failed", werr.Error()
				res.failed++
			case len(unsupported) > 0:
				status, ch.detail = "partial", "skipped "+strings.Join(unsupported, "; ")
				res.delivered++
			default:
				res.delivered++
			}
			res.changes = append(res.changes, ch)
			if err := api.report(r.version.ID, t.name, status, unsupported, errMsg); err != nil {
				reportErr = err
			}
		}
		// Plugins this hub no longer has: only folders carrying our stamp, and only this hub's. line-lx's own skill
		// isn't the hub's.
		for _, name := range sortedKeys(stamps) {
			st := stamps[name]
			if st.Hub != api.hub || inHub[name] || name == bundlePlugin {
				continue
			}
			s.say("removing " + name)
			ch := pluginChange{name: name, version: clean(st.Version), action: "removed"}
			if err := t.remove(name, st); err != nil {
				ch.action, ch.detail = "failed", "can't remove it: "+err.Error()
				res.failed++
			} else {
				res.removed++
			}
			res.changes = append(res.changes, ch)
		}
		// The agent's skill to drive line-lx, the one Claude Code gets from the hub's bundle.
		s.say("writing the " + agentSkillName + " skill")
		var err error
		if res.agentSkill, err = writeAgentSkill(t, api.hub); err != nil {
			res.failed++
			res.changes = append(res.changes, pluginChange{name: agentSkillName, action: "failed", detail: err.Error()})
		}
		_ = t.sweepStaging() // nothing left behind once this target is done
		s.stop()
		show(res)
	}

	if len(results) == 0 {
		return nil, nil, errNoAgent
	}
	if reportErr != nil {
		print(checkRow(c, checkFail, "Hub", plain("Couldn't report every delivery to the hub: "+reportErr.Error())))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, doneRow(failed, time.Since(start), c))
	if failed > 0 || reportErr != nil {
		return results, reportErr, errSilent{}
	}
	return results, nil, nil
}

// syncAgentOut is what a sync did for one agent, in `sync --json`: every field always there, null or empty when it
// says nothing for that agent.
type syncAgentOut struct {
	Target     string      `json:"target"`
	Found      bool        `json:"found"`
	Status     string      `json:"status"`     // ok, skipped, failed or not-found
	Location   *string     `json:"location"`   // Codex and pi: the skills folder
	Plugins    *int        `json:"plugins"`    // Codex and pi: the hub's plugins it has now
	Changes    []changeOut `json:"changes"`    // what this sync changed
	AgentSkill *string     `json:"agentSkill"` // Codex and pi: the use-line-lx skill, added, updated, current, skipped or failed
	Waiting    []string    `json:"waiting"`    // Claude Code: plugins it installs or updates at its next start
	Detail     *string     `json:"detail"`     // why it was skipped or failed, or what to know
	Next       *string     `json:"next"`       // what the person does for the agent to load it
}

type changeOut struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	From    string `json:"from,omitempty"`
	Action  string `json:"action"` // added, updated, removed or failed
	Detail  string `json:"detail,omitempty"`
}

// syncJSON is `sync --json`: every agent line-lx knows, in its order, with what the sync did there.
func syncJSON(hub string, results []*agentResult, reportErr error) object {
	byName := map[string]*agentResult{}
	failed := 0
	for _, r := range results {
		byName[r.name] = r
		failed += r.failed
	}
	changes := func(list []pluginChange) []changeOut {
		out := []changeOut{}
		for _, ch := range list {
			out = append(out, changeOut{Name: ch.name, Version: ch.version, From: ch.from, Action: ch.action, Detail: ch.detail})
		}
		return out
	}
	agents := []syncAgentOut{}
	text := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	for _, target := range []string{claudeTarget, "codex", "pi"} {
		r, found := byName[target]
		a := syncAgentOut{Target: target, Found: found, Status: "not-found", Changes: []changeOut{}, Waiting: []string{}}
		switch {
		case !found:
		case r.skipped != "":
			a.Status, a.Detail = "skipped", text(r.skipped)
		case r.err != "":
			a.Status, a.Detail = "failed", text(r.err)
		case r.claude != nil:
			a.Status, a.Changes = "ok", changes(r.claude.updated)
			a.Waiting = append(append(a.Waiting, r.claude.pending...), r.claude.behind...)
			switch {
			case len(r.claude.updated) > 0:
				a.Next = text("Restart Claude Code to run the new versions.")
			case r.claude.reload:
				a.Next = text("Run /reload-plugins in Claude Code, or restart it.")
			case len(a.Waiting) > 0 || !r.claude.now:
				a.Next = text("Start a new Claude Code session: it installs and updates the plugins as it starts.")
			}
			if r.outdated != "" {
				a.Detail = text(outdatedText(r.outdated))
			}
		default:
			n := r.delivered + r.current
			a.Status, a.Location, a.Plugins, a.Changes, a.AgentSkill = "ok", text(r.where), &n, changes(r.changes), text(r.agentSkill)
			if r.failed > 0 {
				a.Status = "failed"
			}
			if r.delivered+r.removed > 0 || r.agentSkill == "added" || r.agentSkill == "updated" {
				a.Next = text(nextStep(target))
			}
			if r.agentSkill == "skipped" {
				a.Detail = text("A " + bundlePlugin + " folder here isn't line-lx's, so it left it alone, without the " + agentSkillName + " skill.")
			}
		}
		agents = append(agents, a)
	}
	var report *string
	if reportErr != nil {
		msg := reportErr.Error()
		report = &msg
	}
	return doc(hub, object{{"ok", failed == 0 && reportErr == nil}, {"failed", failed}, {"reportError", report}, {"agents", agents}})
}

// syncRows is what a sync did for one agent, for people: its check row, the plugins it changed, and the next step.
func syncRows(r *agentResult, lines map[string]string, c painter) []string {
	name := agentName(r.name)
	var out []string
	add := func(rows []string) { out = append(out, rows...) }
	switch {
	case r.skipped != "":
		add(checkRow(c, checkNone, name, plain("skipped: "+r.skipped+".")))
	case r.err != "":
		add(checkRow(c, checkFail, name, plain(r.err)))
	case r.claude != nil:
		// What Claude Code has against the hub once line-lx is done: only what line-lx saw, never a promise.
		waiting := len(r.claude.pending) + len(r.claude.behind)
		how := "it gets the plugins from its next start"
		switch {
		case !r.claude.now:
		case r.claude.unknown:
			how = "it gets new versions at its next start"
		case r.claude.outdated != "":
			how = "it gets new versions at its next start"
		case waiting > 0:
			how = plural(waiting, "plugin") + " wait for its next start"
		case len(r.claude.unchecked) > 0:
			how = plural(len(r.claude.unchecked), "plugin") + " not compared with the hub"
		default:
			how = "every plugin turned on is at its latest version"
		}
		add(checkRow(c, checkOK, name, plain("connected"), seg{" · " + how, c.dim}))
		add(changeRows(r.claude.updated, lines, c))
		switch {
		case len(r.claude.updated) > 0:
			add(fixRow(c, checkCol, "Restart Claude Code to run the new versions."))
		case r.claude.reload:
			add(fixRow(c, checkCol, "Run /reload-plugins in Claude Code, or restart it."))
		}
		if len(r.claude.unchecked) > 0 && waiting == 0 {
			add(noteRow(c, checkCol, fmt.Sprintf("No version from the hub for %s: line-lx couldn’t compare.", strings.Join(r.claude.unchecked, ", "))))
		}
		if len(r.claude.behind) > 0 {
			add(noteRow(c, checkCol, fmt.Sprintf("It updates %s at its next start instead (%v).", strings.Join(r.claude.behind, ", "), r.claude.behindErr)))
		}
		if r.claude.comeBack {
			add(noteRow(c, checkCol, "The plugins line-lx installed before come back when Claude Code starts again."))
		}
		if len(r.claude.pending) > 0 {
			add(noteRow(c, checkCol, fmt.Sprintf("It installs %s at its next start instead (%v).", strings.Join(r.claude.pending, ", "), r.claude.pendingErr)))
		}
		for _, p := range r.claude.refused {
			add(noteRow(c, checkCol, fmt.Sprintf("Skipped the plugin %q: line-lx refuses its name.", p)))
		}
	default:
		kind, detail := checkOK, []seg{plain(plural(r.delivered+r.current, "plugin")), {" · " + tilde(r.where), c.dim}}
		if r.failed > 0 {
			kind = checkFail
		}
		if len(r.changes) == 0 && r.agentSkill != "added" && r.agentSkill != "updated" {
			detail = append(detail, seg{" · nothing new", c.dim})
		}
		add(checkRow(c, kind, name, detail...))
		add(changeRows(r.changes, lines, c))
		fresh := r.agentSkill == "added" || r.agentSkill == "updated"
		if r.agentSkill == "skipped" {
			add(noteRow(c, checkCol, fmt.Sprintf("Left your own %s folder alone, so the %s skill isn't here: move it away to get it.", bundlePlugin, agentSkillName)))
		}
		if fresh {
			add(noteRow(c, checkCol, fmt.Sprintf("Wrote the %s skill: %s knows how to drive line-lx for you.", agentSkillName, name)))
		}
		if next := nextStep(r.name); next != "" && (r.delivered+r.removed > 0 || fresh) {
			add(fixRow(c, checkCol, next))
		}
	}
	if r.outdated != "" {
		add(checkRow(c, checkWarn, name, plain(outdatedText(r.outdated))))
		add(fixRow(c, checkCol, claudeUpdate))
	}
	return out
}

// changeRows are the plugins a sync changed in an agent, under its row: each with its line's badge, its version,
// and what happened to it.
func changeRows(changes []pluginChange, lines map[string]string, c painter) []string {
	badges := false
	for _, ch := range changes {
		_, ok := lines[ch.name]
		badges = badges || ok
	}
	at := checkCol
	if badges {
		at += 5
	}
	// line-lx's own skill has no version to show.
	v := func(ch pluginChange) string {
		if ch.version == "" {
			return ""
		}
		return "v" + ch.version
	}
	var names, versions int
	for _, ch := range changes {
		names, versions = max(names, cols(ch.name)), max(versions, cols(v(ch)))
	}
	version := at + max(18, names+2)
	action := version + versions + 3
	var out []string
	for _, ch := range changes {
		r := new(row)
		if badges {
			r.at(checkCol, c.badge(lines[ch.name], false))
		}
		r.at(at, seg{ch.name, c.bold}).at(version, plain(v(ch)))
		switch {
		case ch.action == "added":
			r.at(action, seg{"added", c.green})
		case ch.action == "updated" && ch.from != "" && ch.from != ch.version:
			r.at(action, plain("updated"), seg{" from v" + ch.from, c.dim})
		case ch.action == "removed":
			r.at(action, plain("removed"), seg{" · not in the hub anymore", c.dim})
		case ch.action == "failed":
			r.at(action, seg{"failed", c.red})
		default:
			r.at(action, plain(ch.action))
		}
		out = append(out, r.String())
		if ch.detail != "" {
			out = append(out, noteRow(c, at, ch.detail)...)
		}
	}
	return out
}

// doneRow ends a sync: how long it took, and how many deliveries failed.
func doneRow(failed int, took time.Duration, c painter) string {
	done := fmt.Sprintf("Done in %.1fs.", took.Seconds())
	if failed == 0 {
		return new(row).at(2, plain(done)).String()
	}
	return new(row).at(2, seg{fmt.Sprintf("%d failed.", failed), c.red}, plain(" "+done)).String()
}

// installedPlugin is what a target has for one plugin; versionID is empty for Claude Code.
type installedPlugin struct {
	version, versionID, hub string
}

const stateCurrent = "up to date"

// hubState compares an installed plugin with the hub's latest. rels is nil when the hub didn't answer.
func hubState(hub string, rels map[string]release, name string, p installedPlugin) string {
	if p.hub != hub {
		return "from " + p.hub
	}
	if rels == nil {
		return ""
	}
	r, ok := rels[name]
	switch {
	case !ok:
		return "not in the hub anymore"
	case p.versionID == r.version.ID || p.versionID == "" && p.version == r.version.Version:
		return stateCurrent
	default:
		return "update available (" + clean(r.version.Version) + ")"
	}
}

func fileInstalled(t fileTarget) map[string]installedPlugin {
	out := map[string]installedPlugin{}
	for name, s := range t.stamps() {
		out[name] = installedPlugin{version: s.Version, versionID: s.VersionID, hub: s.Hub}
	}
	return out
}

// hubReleases returns the hub's latest releases by plugin name, for list and doctor.
func hubReleases(api *hubClient) (map[string]release, error) {
	rels, err := api.releases()
	if err != nil {
		return nil, err
	}
	out := map[string]release{}
	for _, r := range rels {
		out[r.name] = r
	}
	return out, nil
}

// listReport is `list --json`. guide.md documents it.
type listReport struct {
	Schema     int         `json:"schema"`
	Hub        string      `json:"hub"`
	HubStatus  string      `json:"hubStatus"` // as status's
	HubMessage string      `json:"hubMessage,omitempty"`
	Agents     []listAgent `json:"agents"`
}

type listAgent struct {
	Target   string       `json:"target"`
	Found    bool         `json:"found"`
	Location string       `json:"location,omitempty"` // Codex, pi: the skills folder; Claude Code: its marketplace
	Note     string       `json:"note,omitempty"`     // why its plugins aren't listed
	Plugins  []listPlugin `json:"plugins"`
}

type listPlugin struct {
	Name          string  `json:"name"`
	Version       string  `json:"version"`
	State         string  `json:"state"` // up-to-date, behind, not-in-hub, other-hub, modified, or installed (the hub's latest is unknown)
	LatestVersion *string `json:"latestVersion"`
	From          string  `json:"from,omitempty"`
}

// listState is how an installed plugin stands against the hub, in status's words. A file target's line-lx is
// line-lx's own skill, compared with this line-lx's.
func listState(hub string, rels map[string]release, name string, p installedPlugin, fileTarget bool) listPlugin {
	out := listPlugin{Name: name, Version: clean(p.version), State: pluginInstalled}
	if fileTarget && name == bundlePlugin {
		own := agentSkillRelease().version
		rels = map[string]release{name: {name: name, version: own}}
	}
	switch state := hubState(hub, rels, name, p); {
	case state == stateCurrent:
		out.State = pluginUpToDate
	case strings.HasPrefix(state, "update available"):
		latest := clean(rels[name].version.Version)
		out.State, out.LatestVersion = pluginBehind, &latest
	case state == "not in the hub anymore":
		out.State = pluginNotInHub
	case strings.HasPrefix(state, "from "):
		out.State, out.From = pluginOtherHub, clean(p.hub)
	}
	if out.State == pluginUpToDate {
		out.LatestVersion = &out.Version
	}
	return out
}

func runList() error {
	hub, err := currentHub()
	if err != nil {
		return err
	}
	r := listReport{Schema: outSchema, Hub: hub, HubStatus: hubOK, Agents: []listAgent{}}
	var rels map[string]release
	api, err := newHubClient()
	if err == nil {
		rels, err = hubReleases(api)
	}
	if err != nil {
		// Why there's nothing to compare with, in status's words.
		r.HubStatus, r.HubMessage = hubFailed, err.Error()
		var none errNotSignedIn
		var refused errSignInRefused
		var away errUnreachable
		switch {
		case errors.As(err, &none):
			r.HubStatus = hubSignedOut
		case errors.As(err, &refused):
			r.HubStatus = hubRefused
		case errors.As(err, &away):
			r.HubStatus = hubUnreachable
		}
	}
	plugins := func(installed map[string]installedPlugin, fileTarget bool) []listPlugin {
		out := []listPlugin{}
		for _, name := range sortedKeys(installed) {
			out = append(out, listState(hub, rels, name, installed[name], fileTarget))
		}
		return out
	}
	claude := listAgent{Target: claudeTarget, Found: claudeDetected(), Plugins: []listPlugin{}}
	if claude.Found {
		market, _, _, err := claudeConnection(hub)
		claude.Location = market
		switch {
		case err != nil:
			claude.Note = "can't read its settings: " + err.Error()
		case market == "":
			claude.Note = "not connected to the hub: run `line-lx sync`"
		case !claudeOnPath():
			claude.Note = "connected; line-lx lists its plugins only with `claude` on PATH"
		default:
			// What Claude Code installed from the hub's marketplace, but the bundle: it's not a plugin of the hub.
			versions, err := claudeInstalled(market)
			if err != nil {
				claude.Note = "can't list its plugins: " + err.Error()
				break
			}
			installed := map[string]installedPlugin{}
			for name, v := range versions {
				if !isBundle(name) {
					installed[name] = installedPlugin{version: v, hub: hub}
				}
			}
			claude.Plugins = plugins(installed, false)
		}
	}
	r.Agents = append(r.Agents, claude)
	for _, t := range fileTargets() {
		a := listAgent{Target: t.name, Found: t.detected(), Plugins: []listPlugin{}}
		if a.Found {
			a.Location, a.Plugins = t.dir, plugins(fileInstalled(t), true)
			if agentSkillState(t, hub) == skillModified {
				for i := range a.Plugins {
					if a.Plugins[i].Name == bundlePlugin {
						a.Plugins[i].State = pluginModified
					}
				}
			}
		}
		r.Agents = append(r.Agents, a)
	}
	if jsonOut {
		return printJSON(r)
	}
	renderList(os.Stdout, r, colorDepth(os.Stdout))
	return nil
}

// renderList writes the plugins installed here for people: a section per agent found, a row per plugin.
func renderList(w io.Writer, r listReport, c painter) {
	writeHeader(w, c, []seg{plain("list")}, nil)
	print := func(lines []string) {
		for _, l := range lines {
			fmt.Fprintln(w, l)
		}
	}
	if note, cause := hubNote(statusReport{HubStatus: r.HubStatus, HubMessage: r.HubMessage}); note != "" {
		fmt.Fprintln(w)
		print(paragraph(2, plain(note)))
		if cause != "" {
			print(paragraph(2, seg{cause, c.dim}))
		}
	}
	found := false
	for _, a := range r.Agents {
		if !a.Found {
			continue
		}
		found = true
		fmt.Fprintln(w)
		head := new(row).at(2, seg{agentName(a.Target), c.bold})
		switch {
		case a.Target == claudeTarget && a.Location != "" && a.Note == "":
			head.add(plain("  "), seg{a.Location + " · installed by Claude Code", c.dim})
		case a.Target == claudeTarget && a.Location != "":
			head.add(plain("  "), seg{a.Location, c.dim})
		case a.Location != "":
			head.add(plain("  "), seg{tilde(a.Location), c.dim})
		}
		fmt.Fprintln(w, head.String())
		if a.Note != "" {
			print(paragraph(5, seg{a.Note, c.dim}))
			continue
		}
		if len(a.Plugins) == 0 {
			fmt.Fprintln(w, new(row).at(5, seg{"nothing from line-lx yet", c.dim}).String())
		}
		names, versions := 0, 0
		for _, p := range a.Plugins {
			names, versions = max(names, cols(p.Name)), max(versions, cols(p.Version))
		}
		for _, p := range a.Plugins {
			row := new(row).at(5, seg{p.Name, c.bold}).at(5+names+2, seg{p.Version, c.dim})
			state := seg{"", c.dim}
			switch p.State {
			case pluginUpToDate:
				state = seg{stateCurrent, c.green}
			case pluginBehind:
				state = seg{"update available (" + *p.LatestVersion + ")", c.bold}
			case pluginNotInHub:
				state.text = "not in the hub anymore"
			case pluginOtherHub:
				state.text = "from " + p.From
			case pluginModified:
				state = seg{"changed here: run `line-lx sync`", c.bold}
			}
			if state.text != "" { // without the hub's answer, there's nothing to compare with
				row.at(5+names+2+versions+3, state)
			}
			fmt.Fprintln(w, row.String())
		}
	}
	if !found {
		fmt.Fprintln(w)
		print(paragraph(2, plain(errNoAgent.Error())))
	}
}

// doctorCheck is one of doctor's rows: its outcome, what it checks, what it found (text, then more in dim), what to do
// about it, and a dim note.
type doctorCheck struct {
	id                string // for --json: stable, one per check; "" is its label's
	kind              int
	label, text, more string
	fix, note         string
}

func runDoctor() error {
	hub, err := currentHub()
	if err != nil {
		return err
	}
	checks := doctorChecks(hub)
	if jsonOut {
		if err := printJSON(doctorJSON(hub, checks)); err != nil {
			return err
		}
	} else {
		renderDoctor(os.Stdout, checks, colorDepth(os.Stdout))
	}
	for _, k := range checks {
		if k.kind == checkFail {
			return errSilent{}
		}
	}
	return nil
}

// doctorJSON is `doctor --json`: each check with its outcome, what it found, and the fix. guide.md documents it.
func doctorJSON(hub string, checks []doctorCheck) object {
	type checkOut struct {
		ID     string `json:"id"`
		Label  string `json:"label"`
		Status string `json:"status"` // ok, failed, warning, or none: nothing to check, such as an agent that isn't here
		Detail string `json:"detail"`
		Fix    string `json:"fix,omitempty"`
		Note   string `json:"note,omitempty"`
	}
	out := []checkOut{}
	var problems, warnings int
	for _, k := range checks {
		status := map[int]string{checkOK: "ok", checkFail: "failed", checkWarn: "warning", checkNone: "none"}[k.kind]
		switch k.kind {
		case checkFail:
			problems++
		case checkWarn:
			warnings++
		}
		id := k.id
		if id == "" {
			id = strings.ReplaceAll(strings.ToLower(k.label), " ", "-")
		}
		out = append(out, checkOut{ID: id, Label: k.label, Status: status,
			Detail: strings.TrimPrefix(k.text+k.more, " "), Fix: k.fix, Note: k.note})
	}
	return doc(hub, object{{"ok", problems == 0}, {"problems", problems}, {"warnings", warnings}, {"checks", out}})
}

// doctorChecks checks the hub, the sign-in and each agent. A failure makes doctor exit 1; a warning doesn't.
func doctorChecks(hub string) []doctorCheck {
	var checks []doctorCheck
	add := func(k doctorCheck) { checks = append(checks, k) }

	res, err := httpClient.Get(hub + "/api/health")
	if err == nil {
		res.Body.Close()
		switch res.StatusCode {
		case http.StatusOK:
		case http.StatusServiceUnavailable: // GET /api/health: the hub answers, Postgres doesn't
			err = errors.New("reachable, but its database is down")
		default:
			err = fmt.Errorf("answered %d", res.StatusCode)
		}
	}
	if err != nil {
		add(doctorCheck{kind: checkFail, label: "Hub", text: hostOf(hub), more: " · " + err.Error()})
	} else {
		add(doctorCheck{kind: checkOK, label: "Hub", text: hostOf(hub), more: " · reachable"})
	}

	var rels map[string]release
	api, err := newHubClient()
	if err == nil {
		var m me
		if err = api.do("GET", "/api/me", nil, &m); err == nil {
			add(doctorCheck{kind: checkOK, label: "Sign-in", text: clean(m.User.Name),
				more: " " + clean(m.User.Email) + " · " + clean(m.Org.Name) + " · " + clean(m.Role)})
			if rels, err = hubReleases(api); err != nil {
				add(doctorCheck{kind: checkFail, label: "Plugins", text: "can't list the hub's plugins: " + err.Error()})
			}
			err = nil
		}
	}
	var none errNotSignedIn
	var refused errSignInRefused
	switch {
	case errors.As(err, &none):
		add(doctorCheck{kind: checkFail, label: "Sign-in", text: none.why, fix: "Run `line-lx login`."})
	case errors.As(err, &refused):
		add(doctorCheck{kind: checkFail, label: "Sign-in", text: "the hub didn't accept it", fix: "Run `line-lx login`."})
	case err != nil:
		add(doctorCheck{kind: checkFail, label: "Sign-in", text: err.Error()})
	}

	found := false
	name := agentName(claudeTarget)
	if !claudeDetected() {
		add(doctorCheck{kind: checkNone, label: name, text: "not found"})
	} else {
		found = true
		settings, _ := claudeSettingsPath()
		market, where, problem, err := claudeConnection(hub)
		if err == nil && market == "" && api != nil {
			err = claudeBlocked(api) // the same checks as sync: a reason to skip isn't a failure
		}
		switch {
		case claudeSkipped(err):
			add(doctorCheck{kind: checkNone, label: name, text: err.Error()})
		case err != nil:
			add(doctorCheck{kind: checkFail, label: name, text: err.Error()})
		case market == "":
			add(doctorCheck{kind: checkFail, label: name, text: "not connected to the hub", more: " · " + tilde(settings), fix: "Run `line-lx sync`."})
		case problem != "" && where != settings:
			add(doctorCheck{kind: checkFail, label: name, text: problem, more: " · " + tilde(where), fix: "Ask who manages Claude Code's managed settings."})
		case problem != "":
			add(doctorCheck{kind: checkFail, label: name, text: problem, more: " · " + tilde(where), fix: "Run `line-lx sync`."})
		default:
			add(doctorCheck{kind: checkOK, label: name, text: "connected", more: " · " + tilde(where)})
		}
		// A warning, not a failure: line-lx can't tell the Claude Code of the desktop app or an IDE.
		if claudeOnPath() {
			out, err := claude("--version")
			version, good := claudeVersionOK(string(out))
			switch {
			case err != nil:
				add(doctorCheck{id: "claude-code-version", kind: checkWarn, label: name, text: "can't tell its version: " + err.Error()})
			case !good:
				add(doctorCheck{id: "claude-code-version", kind: checkWarn, label: name, text: outdatedText(version), fix: claudeUpdate})
			default:
				add(doctorCheck{id: "claude-code-version", kind: checkOK, label: name, text: version, more: " · " + minClaudeVersion + " or later"})
			}
		}
		// A warning, as in the session notice: plugins out for a day that Claude Code still lacks.
		if rels != nil && market != "" {
			if hv := askInstalled(api); hv.status == hubOK && hv.workspace != nil {
				slug := hv.workspace.Slug
				if missing, behind := noticeLag(hub, slug, hv, readClaudeLocal(hub, slug), turnedOff(market)); len(missing) > 0 {
					add(doctorCheck{id: "claude-code-plugins", kind: checkWarn, label: name, text: plural(len(missing), "plugin") + " not installed for over a day", more: " · " + names(missing), fix: "Run `line-lx sync`."})
				} else if len(behind) > 0 {
					add(doctorCheck{id: "claude-code-plugins", kind: checkWarn, label: name, text: plural(len(behind), "plugin") + " behind for over a day", more: " · " + names(behind),
						fix: "Send a message in Claude Code: it updates within 10 minutes. Then run `/reload-plugins`."})
				}
			}
		}
		// A warning: the next report that reaches the hub clears it.
		if msg := droppedText(readDropped()); msg != "" {
			text, fix, _ := strings.Cut(msg, ". ")
			add(doctorCheck{kind: checkWarn, label: "Reports", text: text, fix: fix + "."})
		}
	}

	// compare says how a target's plugins stand against the hub's latest versions.
	compare := func(installed map[string]installedPlugin) (bool, string) {
		if rels == nil {
			return true, plural(len(installed), "plugin") + " installed"
		}
		var current int
		for name := range rels {
			if p, has := installed[name]; has && hubState(hub, rels, name, p) == stateCurrent {
				current++
			}
		}
		return current == len(rels), fmt.Sprintf("%d of %s up to date", current, plural(len(rels), "plugin"))
	}
	for _, t := range fileTargets() {
		if !t.detected() {
			add(doctorCheck{kind: checkNone, label: agentName(t.name), text: "not found"})
			continue
		}
		found = true
		good, msg := compare(fileInstalled(t))
		k := doctorCheck{kind: checkOK, label: agentName(t.name), text: tilde(t.dir), more: " · " + msg, note: t.restart}
		if !good {
			k.kind, k.fix = checkFail, "Run `line-lx sync`."
		}
		add(k)
		// line-lx's own skill, which tells the agent how to drive line-lx: a warning, as sync puts it back.
		if why := agentSkillProblem(agentSkillState(t, hub)); why != "" {
			add(doctorCheck{id: t.name + "-agent-skill", kind: checkWarn, label: agentName(t.name), text: why, fix: "Run `line-lx sync`."})
		}
	}
	if !found {
		add(doctorCheck{kind: checkFail, label: "Agents", text: "none found", fix: "Install Codex, pi or Claude Code."})
	}
	return checks
}

// renderDoctor writes doctor's checks, a row each with its fix under it, then how many problems and warnings.
func renderDoctor(w io.Writer, checks []doctorCheck, c painter) {
	writeHeader(w, c, []seg{plain("doctor")}, nil)
	fmt.Fprintln(w)
	var problems, warnings int
	for _, k := range checks {
		text := plain(k.text)
		if k.kind == checkNone {
			text.paint = c.dim
		}
		rows := checkRow(c, k.kind, k.label, text, seg{k.more, c.dim})
		if k.fix != "" {
			rows = append(rows, fixRow(c, checkCol, k.fix)...)
		}
		if k.note != "" {
			rows = append(rows, noteRow(c, checkCol, k.note)...)
		}
		for _, r := range rows {
			fmt.Fprintln(w, r)
		}
		switch k.kind {
		case checkFail:
			problems++
		case checkWarn:
			warnings++
		}
	}
	fmt.Fprintln(w)
	var sum []seg
	if problems > 0 {
		sum = append(sum, seg{plural(problems, "problem"), c.red})
	}
	if warnings > 0 {
		if len(sum) > 0 {
			sum = append(sum, seg{" · ", c.dim})
		}
		sum = append(sum, seg{plural(warnings, "warning"), c.bold})
	}
	if len(sum) == 0 {
		sum = []seg{{"All good.", c.green}}
	}
	fmt.Fprintln(w, new(row).at(2, sum...).String())
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	switch word {
	case "person":
		return fmt.Sprintf("%d people", n)
	case "entry":
		return fmt.Sprintf("%d entries", n)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
