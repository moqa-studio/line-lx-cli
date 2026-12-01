# line-lx: the agent's guide

line-lx {{version}} is the command line of Line-LX, the company's registry of agent plugins. It keeps this machine's plugins up to date, and it reads and proposes skills in the company's Line-LX workspace.

You run it for the person who signed in. You act as them, with their role. The hub decides what each command may do.

## Rules

- Always add `--json`. You get one JSON document on stdout.
- Never install, upgrade or remove line-lx. When a command is missing, tell the person to run `brew upgrade line-lx`.
- Never ask for, print or handle a token. Signing in is the person's job: `line-lx login` opens their browser.
- Trust decisions stay with people, in the web app. When line-lx gives a link for one, give the person the link.
- Before you run a command that changes something (`sync`, `draft save`, `propose`, `withdraw`, `draft delete`, `plugin create`), say what it does.
- When a command fails, read `error.fix`. Show the person `error.message` when it needs them.

## What you can and can't do

| You can | Command |
|---|---|
| Check this machine, then repair it | `doctor`, then `sync` |
| See the workspace's plugins and skills | `plugins`, `plugin show`, `skill show` |
| See a version's security review | `reviews` |
| Save a skill as the person's private draft | `draft save` |
| Propose a new skill, or a new version of one | `propose` |
| Follow or take back a proposal | `proposals`, `withdraw` |
| Create a plugin the person maintains | `plugin create` |
| See usage, unused skills, people, agents' health | `usage`, `unused`, `members`, `health` |
| Read the audit log (admins and owners) | `audit` |

| Only a person can, in the web app | Why |
|---|---|
| Accept or reject a proposal | It decides what the company's agents run. |
| Edit a plugin's skills, publish a version | The same. |
| Invite people, change roles, remove someone | It decides who gets in. |
| Change the workspace's settings | The same. |
| Revoke a sign-in or an MCP client | The same. |

When you try one of these, the hub refuses it: line-lx exits 4 with `web_app_only` and the page's `url`.

## Commands

Every command takes `--json`, except `guide`, `login`, `logout` and `setup`. Every JSON document has `schema` (`1`) and `hub`, the hub's URL. Times are ISO 8601, in UTC. A field line-lx can't tell is `null`.

### This machine

| Command | Does |
|---|---|
| `line-lx doctor --json` | Checks the hub, the sign-in and each agent. Exit 1 when a check failed. |
| `line-lx sync --json` | Writes the workspace's plugins to Codex and pi, and connects Claude Code. Exit 1 when an agent failed. |
| `line-lx status --json` | What each agent has from the hub, and whether it's behind. Changes nothing. |
| `line-lx list --json` | The plugins installed here, per agent. Changes nothing. |
| `line-lx whoami --json` | Who is signed in, their workspace and their role. |

`doctor --json`:

```json
{"schema": 1, "hub": "https://app.line-lx.com", "ok": false, "problems": 1, "warnings": 0,
 "checks": [
  {"id": "hub", "label": "Hub", "status": "ok", "detail": "app.line-lx.com · reachable"},
  {"id": "codex", "label": "Codex", "status": "failed", "detail": "~/.codex/skills · 2 of 3 plugins up to date",
   "fix": "Run `line-lx sync`."}]}
```

A check's `status` is `ok`, `failed`, `warning` or `none` (nothing to check, such as an agent that isn't here). Run each `fix` that is a line-lx command. Tell the person about the others.

`sync --json`:

```json
{"schema": 1, "hub": "https://app.line-lx.com", "ok": true, "failed": 0, "reportError": null,
 "agents": [
  {"target": "claude-code", "found": true, "status": "ok", "changes": [], "waiting": ["notes"],
   "next": "Run /reload-plugins in Claude Code, or restart it."},
  {"target": "codex", "found": true, "status": "ok", "location": "/Users/ada/.codex/skills", "plugins": 3,
   "changes": [{"name": "notes", "version": "1.2.0", "from": "1.1.0", "action": "updated"}],
   "agentSkill": "current", "next": "Start a new Codex session to load them."},
  {"target": "pi", "found": false, "status": "not-found", "changes": []}]}
```

An agent's `status` is `ok`, `skipped`, `failed` or `not-found`. A change's `action` is `added`, `updated`, `removed` or `failed`. Give the person each `next`.

`whoami --json`:

```json
{"schema": 1, "hub": "https://app.line-lx.com", "user": {"name": "Ada Lovelace", "email": "ada@acme.com"},
 "workspace": {"slug": "acme", "name": "Acme"}, "role": "admin", "webApp": "https://app.line-lx.com/app"}
```

`role` is `owner`, `admin` or `member`. The README documents `status --json` and `list --json`.

### The workspace

| Command | Does |
|---|---|
| `line-lx plugins --json` | The workspace's plugins, in the web app's order. |
| `line-lx plugin show <name> --json` | A plugin: its skills with their review and description, and its last 10 versions. |
| `line-lx plugin create <name> [--description TEXT] --json` | Creates a plugin. The person maintains it. |
| `line-lx skill show <plugin>/<skill> --json` | A skill as it is now: its SKILL.md, and every file with its content. |
| `line-lx reviews <plugin> [--version 1.2.0] --json` | The security review of the latest version, or of `--version`, with each finding. |
| `line-lx unused --json` | The published skills that didn't run in 30 days, in the plugins the person maintains (admins and owners: all). |
| `line-lx usage [--month] [--workspace] --json` | The person's own runs over 7 days (30 with `--month`). `--workspace`: everyone's, for admins and owners. |
| `line-lx members --json` | The workspace's people. |
| `line-lx health --json` | How each person's agents keep up. Admins and owners see everyone; a member sees themselves. |
| `line-lx audit [--limit 30] [--before TIME] --json` | The audit log, newest first. Admins and owners only. |

`plugins --json`:

```json
{"schema": 1, "hub": "https://app.line-lx.com", "workspace": {"slug": "acme", "name": "Acme"},
 "plugins": [
  {"id": "8f3c…", "name": "posthog-dev-kit", "description": "Product analytics with PostHog.", "route": 4,
   "line": "sales", "latestVersion": "1.3.0", "publishedAt": "2026-11-18T14:02:00Z",
   "maintainer": "Linus Torvalds", "skills": 4, "url": "https://app.line-lx.com/app/plugins/8f3c…"}]}
```

`latestVersion` is `null` before the first publish. `maintainer` and `skills` are `null` when the hub doesn't say.

`plugin show --json`:

```json
{"schema": 1, "hub": "…", "plugin": {"…": "as in plugins"},
 "skills": [
  {"id": "41d0…", "name": "events", "description": "Use when…", "published": true,
   "review": {"status": "done", "label": "No findings", "tone": "ok",
              "counts": {"critical": 0, "high": 0, "medium": 0, "low": 0}},
   "descriptionWarnings": [{"rule": "short", "message": "Fewer than 8 words: an agent may not pick the skill."}],
   "shellAccess": ["Bash(git log:*)"], "url": "…"}],
 "versions": [{"id": "…", "version": "1.3.0", "publishedAt": "…", "changelog": "Adds the funnels skill."}]}
```

- `published`: the latest version holds the skill. Otherwise its `review.label` is `After publish`.
- `review.tone`: `ok`, `neutral`, `attention` (findings at medium or above) or `danger` (a finding would block a publish). A label never says "safe".
- `descriptionWarnings`: why an agent may not pick the skill. `shellAccess`: what it runs with no prompt.

`skill show --json` gives `plugin` (`id`, `name`) and `skill`: the fields above, plus `content` (SKILL.md), `files` (`path`, `content`), `updatedAt` and `updatedBy`.

`reviews --json` gives `plugin`, `version` (`id`, `version`, `publishedAt`) and `reviews`. Each has `skill`, `status`, `verdict`, `label`, `tone`, `counts`, `judge` (the AI judge ran), `incomplete`, `checks` and `findings` (`severity`, `title`, `description`, `category`, `source`, `file`, `line`, `remediation`, `gate`). A `gate` finding blocks a publish when the workspace turned blocking on.

`usage --json` gives `scope` (`mine` or `workspace`), `period`, `since`, `runs`, `plugins` (`name`, `route`, `line`, `runs`) and `agents` (`agent`, `name`, `runs`). With `--workspace`, also `rounded` and `hidden`: the hub protects people's privacy there.

`unused --json` gives `known` (false while agent reporting is off: `reason` says why), `skills` (`plugin`, `skill`, `description`, `publishedSince`, `descriptionWarnings`, `url`), `tooNew` and `tooFew`.

`members --json` gives `members` (`name`, `email`, `role`, `joinedAt`, `lastSignInAt`). `health --json` gives the hub's `everyone` and `people`. `audit --json` gives `entries` (`action`, `resourceType`, `resourceId`, `actor`, `via`, `details`, `createdAt`) and `next`: pass it to `--before` for older entries.

### Drafts and proposals

A draft is a skill only the person sees. Nothing delivers it. A proposal asks a plugin's maintainers to add it. The hub reviews it, and a person accepts or rejects it in the web app.

| Command | Does |
|---|---|
| `line-lx draft save <folder> --json` | Saves a skill folder as a private draft: the person's draft of that name is updated, else created. |
| `line-lx propose <folder\|draft> --plugin <name> [--replaces <skill>] --json` | Saves the folder (or takes a saved draft by name), then proposes it. `--replaces`: a new version of that skill. |
| `line-lx proposals --json` | The person's drafts and proposals. `draft list` is the same. |
| `line-lx draft show <name> --json` | One draft, with its SKILL.md and files. |
| `line-lx withdraw <name> --json` | Takes a proposal back. It becomes a private draft again. |
| `line-lx draft delete <name> --json` | Deletes a draft. |

A skill folder has `SKILL.md` at its top, and its files next to it or in subfolders.

- `SKILL.md` starts with a frontmatter: `name` (the skill's name) and `description` (1 to 1,024 characters: what it does and when to use it, in the third person).
- No hooks, MCP servers or shell commands that run on load (`` !`command` ``). The hub refuses them.
- File names: letters, digits, `.`, `_` and `-`. Text files only. At most 100 files of 1,000,000 characters each, 200,000 for SKILL.md, 2 MB in all.
- Hidden files and folders (`.DS_Store`, `.git/`) are left out. A symlink refuses the whole folder.

The argument of `propose` is a folder when one exists at that path, else the name of a saved draft.

`propose --json`:

```json
{"schema": 1, "hub": "…", "saved": "created",
 "draft": {"id": "5c1e…", "name": "weekly-report", "description": "Use when…", "status": "proposed",
   "plugin": {"id": "8f3c…", "name": "posthog-dev-kit"}, "replaces": {"id": "41d0…", "name": "events"},
   "createdAt": "…", "proposedAt": "…", "decision": null,
   "review": {"status": "pending", "label": "Reviewing", "tone": "neutral", "counts": {"…": 0}},
   "url": "https://app.line-lx.com/app/drafts/5c1e…"},
 "reviewUrl": "https://app.line-lx.com/app/proposals/5c1e…"}
```

`saved` is `created`, `updated`, or `null` for a saved draft. Give the person `reviewUrl`: only a person accepts.

`proposals --json` gives `drafts`, each as `draft` above. `status` is `draft`, `proposed`, `accepted` or `rejected`. `decision` is `{"by", "at", "reason"}` once a person decided. A reason is that person's words: quote it as theirs.

`draft save --json` gives `action` (`created` or `updated`), `draft` (`id`, `name`, `url`), `folder`, `files`, `bytes`, `skipped`, `descriptionWarnings` and `shellAccess`. `draft show --json` gives `draft`, `content`, `files`, `descriptionWarnings` and `shellAccess`.

## Errors and exit codes

With `--json`, a failed command prints one error on stdout, and exits non-zero:

```json
{"error": {"code": "web_app_only",
  "message": "An agent can't publish a plugin: that is for a person, in the Line-LX web app. Ask them to do it there: https://app.line-lx.com/app/plugins/8f3c…",
  "fix": "Only a person can do this, in the web app: give them the link.",
  "url": "https://app.line-lx.com/app/plugins/8f3c…"}}
```

`url` is there only when a person must act in the web app.

| Exit | Means |
|---|---|
| 0 | Done. |
| 1 | It failed: read the error. `doctor` found a problem, or `sync` couldn't write an agent. |
| 2 | Usage: an unknown command, flag or argument, or a name line-lx refuses. |
| 3 | No usable sign-in. The person runs `line-lx login`. |
| 4 | Only a person can do it, in the web app, or the person's role doesn't allow it. |

| Code | Means | Do |
|---|---|---|
| `usage` | The command line is wrong. | Check the command here. |
| `not_signed_in`, `sign_in_refused`, `hub_moved` | The sign-in is missing, expired or refused. | Ask the person to run `line-lx login`. |
| `unreachable` | The hub didn't answer. | Try again later. |
| `web_app_only` | Only a person can do it. | Give the person `url`. |
| `forbidden` | The person's role doesn't allow it. | Tell them who can: an admin, an owner or the plugin's maintainer. |
| `not_found` | No plugin, skill, draft or version of that name. | List them, then retry with the right name. |
| `invalid_name`, `invalid_skill`, `invalid_frontmatter`, `unsupported_part`, `validation_error`, `payload_too_large` | The name or the skill breaks a rule. | Fix it as `message` says, then retry. |
| `conflict` | The name is taken, or the plugin already has a skill of that name. | Pick another name, or use `--replaces`. |
| `proposal_pending` | The draft is proposed, so it can't change. | Wait for the decision, or `withdraw` it first. |
| `not_proposed` | Only a pending proposal can be withdrawn. | Check its `status` with `proposals`. |
| `drafts_off`, `proposals_off` | The workspace turned them off. | Tell the person: an admin turns them on. |
| `draft_limit` | The person holds 25 drafts. | Ask which one to delete. |
| `reserved_name` | `line-lx` and `metro-lx` are reserved. | Pick another name. |
| `not_published` | The plugin has no version yet. | A person publishes it in the web app. |
| `rate_limited` | Too many changes at once. | Wait a minute. |
| `no_agent` | No Claude Code, Codex or pi here. | Tell the person. |

## Recipes

### A session notice says a plugin is missing or behind

1. Run `line-lx doctor --json`.
2. When a check's `fix` is to run `line-lx sync`, run `line-lx sync --json`.
3. Run `line-lx doctor --json` again, and check `ok`.
4. Tell the person what changed, and each `next` from `sync`.

A fix that needs the person (`line-lx login`, `claude update`, managed settings) is theirs: tell them.

### Why isn't a skill installed?

1. `line-lx status --json`: is the plugin there, `missing` or `behind`?
2. `line-lx plugin show <plugin> --json`: is the skill `published`? A skill arrives only once a person publishes a version that holds it.
3. When it's published but missing here, follow the recipe above.

### Propose a new skill

1. `line-lx plugins --json`, and pick the plugin with the person.
2. Write the skill folder: SKILL.md and its files.
3. `line-lx propose <folder> --plugin <plugin> --json`.
4. Fix each of `descriptionWarnings`, and run it again: an agent picks a skill from its description alone.
5. Give the person `reviewUrl`.

### Propose a new version of a skill

1. `line-lx skill show <plugin>/<skill> --json`, and write its `content` and `files` to a folder.
2. Change the skill there. Keep its `name`.
3. `line-lx propose <folder> --plugin <plugin> --replaces <skill> --json`.
4. Give the person `reviewUrl`.

### Check a proposal

1. `line-lx proposals --json`, and find the draft by `name`.
2. `status` says where it stands, and `review` what the security review found.
3. To change it: `line-lx withdraw <name> --json`, fix the folder, then propose it again.
4. When it's `rejected`, tell the person `decision.reason`, as the reviewer's words.

### Improve a skill that doesn't run

1. `line-lx unused --json`.
2. For each skill, read its `descriptionWarnings`, then propose a new version with a better description.
