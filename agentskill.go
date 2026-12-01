package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
)

// --- The agent's skill: how an agent learns to drive line-lx. ---
//
// Claude Code gets the skill use-line-lx from the hub's bundle plugin, line-lx. Codex and pi get it from `line-lx
// sync`, written and stamped as the hub's plugins are, under the bundle's name: ~/.codex/skills/line-lx--use-line-lx
// and ~/.pi/agent/skills/line-lx/use-line-lx. Its text is the hub's, word for word: it sends the agent to `line-lx
// guide`, which this binary prints, so the skill never has to change with the commands.

const agentSkillName = "use-line-lx"

const agentSkillText = `---
name: use-line-lx
description: Use the line-lx CLI to check, sync and repair this machine's Line-LX plugins, and to read or propose skills in the company's Line-LX workspace (plugins, skills, reviews, usage, people, audit). Use when a Line-LX session notice reports a problem, or when the person asks about their company's plugins or skills, wants a skill added or changed, or asks anything about their Line-LX workspace.
---

# Use line-lx

Run ` + "`line-lx guide`" + ` first: it prints how to drive line-lx as an agent, every command with ` + "`--json`" + `, and what each error means. Then do the task with those commands.

If ` + "`line-lx guide`" + ` is an unknown command, line-lx is older than 0.4.6: tell the person to run ` + "`brew upgrade line-lx`" + `. Never install or upgrade line-lx yourself, and never ask for or handle a token.

You act as the person, with their role. You can't approve or publish a version, accept a proposal, manage people or change settings: give the person the web app link line-lx prints instead.
`

// agentSkillRelease is the skill as a release of the bundle, for fileTarget.write: its version is the first 12 hex
// digits of its text's sha256, as Claude Code versions the hub's bundle, so a new text is written once.
func agentSkillRelease() release {
	sum := sha256.Sum256([]byte(agentSkillText))
	v := hex.EncodeToString(sum[:])[:12]
	r := release{name: bundlePlugin, version: pluginVersion{ID: bundlePlugin + "/" + v, Version: v}}
	r.version.Snapshot.Skills = []skill{{Name: agentSkillName, Content: agentSkillText}}
	return r
}

// agentSkillDir is where the skill goes: the folder line-lx owns once it has its stamp.
func (t fileTarget) agentSkillDir() string {
	if t.flat {
		return filepath.Join(t.dir, bundlePlugin+"--"+agentSkillName)
	}
	return filepath.Join(t.dir, bundlePlugin)
}

// The state of the skill in a Codex or pi folder, against this line-lx's.
const (
	skillCurrent  = "current"
	skillMissing  = "missing"  // no stamp, and no folder of its name
	skillNotOurs  = "not-ours" // a folder of its name without line-lx's stamp: the person's own
	skillOtherHub = "other-hub"
	skillBehind   = "behind"   // an older line-lx wrote it
	skillModified = "modified" // its SKILL.md isn't the text line-lx wrote: changed, or gone
)

// agentSkillState reads the skill in a Codex or pi folder: its stamp, and its SKILL.md against the text.
func agentSkillState(t fileTarget, hub string) string {
	st, had := t.stamps()[bundlePlugin]
	switch {
	case !had && exists(t.agentSkillDir()):
		return skillNotOurs
	case !had:
		return skillMissing
	case st.Hub != hub:
		return skillOtherHub
	case st.VersionID != agentSkillRelease().version.ID:
		return skillBehind
	}
	path := filepath.Join(t.agentSkillDir(), "SKILL.md")
	if !t.flat {
		path = filepath.Join(t.agentSkillDir(), agentSkillName, "SKILL.md")
	}
	f, err := openRegular(path)
	if err != nil {
		return skillModified
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(len(agentSkillText))+1))
	if err != nil || string(data) != agentSkillText {
		return skillModified
	}
	return skillCurrent
}

// agentSkillProblem is what doctor says of the skill's state, or "" when there's nothing to say.
func agentSkillProblem(state string) string {
	switch state {
	case skillModified:
		return "the " + agentSkillName + " skill was changed here"
	case skillBehind:
		return "the " + agentSkillName + " skill is from another line-lx"
	case skillMissing, skillOtherHub:
		return "the " + agentSkillName + " skill isn't here yet"
	}
	return ""
}

// writeAgentSkill writes the skill to a Codex or pi folder, unless it's there as line-lx wrote it: "added", "updated"
// (a new text, or one changed here), "current", or "skipped" when a folder of its name isn't line-lx's. line-lx only
// touches its own stamp's folders: one it wrote for another hub holds the same skill, so it is replaced.
func writeAgentSkill(t fileTarget, hub string) (string, error) {
	state := agentSkillState(t, hub)
	switch state {
	case skillCurrent:
		return "current", nil
	case skillNotOurs:
		return "skipped", nil
	case skillOtherHub:
		if err := t.remove(bundlePlugin, t.stamps()[bundlePlugin]); err != nil {
			return "failed", err
		}
	}
	if _, err := t.write(hub, agentSkillRelease()); err != nil {
		return "failed", err
	}
	if state == skillBehind || state == skillModified {
		return "updated", nil
	}
	return "added", nil
}
