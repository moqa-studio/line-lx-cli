package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// --- The hub's workspace API, as the workspace and draft commands read it. ---
//
// Every shape line-lx reads from the hub's workspace routes is here, checked once: names that aren't valid hub names
// are dropped, text that reaches a terminal is cleaned and bounded. docs/hub-api.md in the hub documents the routes.
// The drafts' proposal fields (status, plugin, replaces, decision, review, reviewUrl) are the hub's MOQA-778 contract:
// apiDraft and draftReview read them, and nothing else does.

// hubPlugin is a plugin from GET /api/plugins, which lists them oldest first: a plugin's place there is its line.
type hubPlugin struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	CreatedBy     *string        `json:"createdBy"`
	LatestVersion *latestVersion `json:"latestVersion"`
	place         int
}

type latestVersion struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	PublishedAt string `json:"publishedAt"`
}

// line is the plugin's line, as the web app's sidebar colours it: the next line by its place, from the first again
// after the sixth (the hub's lib/lines.ts).
func (p hubPlugin) line() string { return lineNames[p.place%len(lineNames)] }

// lineNames are the lines in route order: route 1 is engineering.
var lineNames = []string{"engineering", "product", "marketing", "sales", "support", "everyone"}

// apiSkill is a skill from GET /api/plugins/{id}/skills: as it is now, published or not.
type apiSkill struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	Content             string               `json:"content"`
	Files               []skillFile          `json:"files"`
	UpdatedBy           *string              `json:"updatedBy"`
	UpdatedAt           string               `json:"updatedAt"`
	ShellAccess         []string             `json:"shellAccess"`
	DescriptionWarnings []descriptionWarning `json:"descriptionWarnings"`
}

// descriptionWarning says why an agent may not pick a skill from its description (the hub's description check).
type descriptionWarning struct {
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// apiVersion is a published version, from GET /api/plugins/{id}/versions: only what line-lx shows of it.
type apiVersion struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Changelog   string `json:"changelog"`
	PublishedAt string `json:"publishedAt"`
	Snapshot    struct {
		Skills []snapshotSkill `json:"skills"`
	} `json:"snapshot"`
}

// snapshotSkill is a skill in a version's snapshot: only its name, for which skills are published.
type snapshotSkill struct {
	Name string `json:"name"`
}

// apiReview is a skill's security review in a version, from GET /api/versions/{id}/reviews (with its findings).
type apiReview struct {
	Skill       string         `json:"skill"`
	Status      string         `json:"status"`  // pending, done or failed
	Verdict     *string        `json:"verdict"` // no_findings, notes, review or flagged; null until done
	Counts      map[string]int `json:"counts"`
	Incomplete  []string       `json:"incomplete"`
	Judge       bool           `json:"judge"`
	Checks      []reviewCheck  `json:"checks"`
	Findings    []apiFinding   `json:"findings"`
	CarriedFrom *struct {
		Version string `json:"version"`
	} `json:"carriedFrom"`
}

type reviewCheck struct {
	Source string  `json:"source"` // cisco, metro, gitleaks or judge
	Status string  `json:"status"` // ran, partial, not_run or off
	Reason *string `json:"reason"`
}

type apiFinding struct {
	Source      string  `json:"source"`
	Category    string  `json:"category"`
	Severity    string  `json:"severity"` // critical, high, medium, low or info
	Title       string  `json:"title"`
	Description string  `json:"description"`
	File        *string `json:"file"`
	Line        *int    `json:"line"`
	Remediation *string `json:"remediation"`
	Gate        bool    `json:"gate"` // it would block a publish, with blocking on
}

// member is one of the workspace's people, from GET /api/members.
type member struct {
	UserID       string  `json:"userId"`
	Name         string  `json:"name"`
	Email        string  `json:"email"`
	Role         string  `json:"role"`
	JoinedAt     string  `json:"joinedAt"`
	LastSignInAt *string `json:"lastSignInAt"`
}

// listPlugins asks the hub for the workspace's plugins, in its order (oldest first, the lines' order). A plugin whose
// name isn't a valid one is left out, but keeps its place: the others keep their line.
func listPlugins(api *hubClient) ([]hubPlugin, error) {
	var all []hubPlugin
	if err := api.do("GET", "/api/plugins", nil, &all); err != nil {
		return nil, err
	}
	out := []hubPlugin{}
	for i, p := range all {
		if validName(p.Name) && p.ID != "" {
			p.place, p.Description = i, bounded(p.Description, 1000)
			if p.LatestVersion != nil && checkedVersion(&p.LatestVersion.Version) == nil {
				p.LatestVersion = nil
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// findPlugin is the workspace's plugin of that name.
func findPlugin(api *hubClient, name string) (hubPlugin, error) {
	if !validName(name) {
		return hubPlugin{}, badName("plugin", name)
	}
	plugins, err := listPlugins(api)
	if err != nil {
		return hubPlugin{}, err
	}
	for _, p := range plugins {
		if p.Name == name {
			return p, nil
		}
	}
	return hubPlugin{}, &cliError{code: "not_found", message: "Your workspace has no plugin named " + name + ".",
		fix: "Run `line-lx plugins --json` for the plugins' names.", exit: exitFailed}
}

// badName refuses a name the hub would refuse, before asking it.
func badName(what, name string) error {
	return &cliError{code: "invalid_name", message: what + " names are lowercase letters, digits and single dashes, at most 64 characters: " + strings.Trim(clean(name), " ") + " isn't one.",
		fix: "Check the name.", exit: exitUsage}
}

// pluginSkills asks for a plugin's skills as they are now. A token doesn't get those the hub refuses, nor those moved
// in from a draft and not published since.
func pluginSkills(api *hubClient, id string) ([]apiSkill, error) {
	var all []apiSkill
	if err := api.do("GET", "/api/plugins/"+url.PathEscape(id)+"/skills", nil, &all); err != nil {
		return nil, err
	}
	out := []apiSkill{}
	for _, s := range all {
		if validName(s.Name) {
			out = append(out, s)
		}
	}
	return out, nil
}

// versionReviews asks for the reviews of a version's skills, with their findings, by skill.
func versionReviews(api *hubClient, versionID string) (map[string]apiReview, error) {
	var all []apiReview
	if err := api.do("GET", "/api/versions/"+url.PathEscape(versionID)+"/reviews", nil, &all); err != nil {
		return nil, err
	}
	out := map[string]apiReview{}
	for _, r := range all {
		if validName(r.Skill) {
			out[r.Skill] = r
		}
	}
	return out, nil
}

// memberNames is who each user id is, for a plugin's maintainer and a skill's editor. Best effort: a hub that
// doesn't give the people to a token gives no names.
func memberNames(api *hubClient) map[string]string {
	var all []member
	names := map[string]string{}
	if api.do("GET", "/api/members", nil, &all) == nil {
		for _, m := range all {
			names[m.UserID] = bounded(m.Name, 100)
		}
	}
	return names
}

// nameOf is the name of a user id, or nil.
func nameOf(names map[string]string, id *string) *string {
	if id == nil || names[*id] == "" {
		return nil
	}
	n := names[*id]
	return &n
}

// eachAtOnce runs f for each item, 8 at a time, and waits for them all.
func eachAtOnce[T any](items []T, f func(int, T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, item := range items {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			f(i, item)
		}()
	}
	wg.Wait()
}

// --- Reviews, as the web app's badges say them ---

// reviewBadge is a review as the web app's badge says it, in status's terms (label, tone, counts): the hub's
// lib/review-badge.ts, for the routes that give the review itself, not its badge. nil for no review.
func reviewBadge(r *apiReview) *statusReview {
	if r == nil {
		return nil
	}
	b := &statusReview{Status: r.Status, Counts: reviewCounts{Critical: r.Counts["critical"], High: r.Counts["high"], Medium: r.Counts["medium"], Low: r.Counts["low"]}}
	switch {
	case r.Status == "pending":
		b.Label, b.Tone = "Reviewing", "neutral"
		return b
	case r.Status != "done" || r.Verdict == nil:
		b.Status, b.Label, b.Tone = "failed", "Review didn’t run", "neutral"
		return b
	}
	judge := r.Judge
	info := r.Counts["info"]
	notes := func(n int) string { return plural(n, "info note") }
	switch *r.Verdict {
	case "flagged":
		b.Label, b.Tone = "Flagged", "danger"
	case "review":
		b.Label, b.Tone = "To review", "attention"
	case "notes":
		b.Label, b.Tone = "Low notes", "neutral"
	case "no_findings":
		switch {
		case !judge && info > 0:
			b.Label, b.Tone = "Static: "+notes(info), "neutral"
		case !judge:
			b.Label, b.Tone = "No static findings", "neutral"
		case info > 0:
			b.Label, b.Tone = notes(info), "ok"
		default:
			b.Label, b.Tone = "No findings", "ok"
		}
	default:
		return nil
	}
	// Some checks didn't run: what it found stands, but it isn't the whole review, so never green.
	var missing []string
	for _, line := range r.Incomplete {
		short := "Cisco in part"
		switch {
		case strings.HasPrefix(line, "AI judge"):
			short = "no AI judge"
		case strings.HasPrefix(line, "Secret scan"):
			short = "no secret scan"
		}
		if !slices.Contains(missing, short) {
			missing = append(missing, short)
		}
	}
	if len(missing) > 0 {
		b.Label += " · " + strings.Join(missing, ", ")
		if b.Tone == "ok" {
			b.Tone = "neutral"
		}
	}
	return b
}

// noReview is the badge of a skill that has no review: not in a published version yet, or not reviewed.
func noReview(label string) *statusReview {
	return &statusReview{Status: "none", Label: label, Tone: "neutral"}
}

// --- Times and sizes, for people ---

// when is an ISO time from the hub, as status says times ("2h ago", "18 Nov 2026"); "—" when it isn't one.
func when(s string, now time.Time) string { return ago(parseTime(&s), now) }

// size is a number of bytes for people: "640 B", "2.1 KB", "1.4 MB".
func size(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1000*1000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000), ".0") + " KB"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1000/1000), ".0") + " MB"
}
