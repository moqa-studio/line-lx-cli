# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.7] - 2026-12-01

### Changed

- Output for people takes the terminal's width, from 60 to 160 columns (`COLUMNS` when the terminal doesn't say), instead of 80 always. Right-aligned text (who is signed in, dates, counts) ends at the terminal's edge, and audit details, finding titles, emails and descriptions are no longer cut or wrapped at 80. Sentences still wrap at 100 columns at most. In a narrow terminal, text that doesn't fit goes on the next row instead of past the edge, and the maintainer in `plugins` or the email in `members` is left out when there's no room for it. Output that isn't a terminal (piped, redirected) stays at 80, and `--json` doesn't change.
- `status` draws no boxes: each agent is a heading with a hairline to the edge, and its plugins sit under it, so copied text has no `│` in it. The count of what's up to date comes first, then its line. `plugin show` puts its skills and versions under headings too.
- `status` shows a skill's review only when it asks something of you: flagged, to review, low notes or worse, still running, didn't run, or some checks didn't run. A clean review, or one with info notes only, shows nothing there; `line-lx reviews <plugin>` and `plugin show` still show every review.
- `audit` puts an entry's details on its row when they fit, else under its action.
- An unknown version or date shows nothing, not `—`, in `status`, `plugins` and `audit`.

## [0.4.6] - 2026-12-01

### Added

- An agent can drive line-lx for its person, as Rex's agents drive Rex. `line-lx guide` prints the agent's guide in Markdown: what the agent may and may not do, every command with `--json` and an example of its JSON, the errors and exit codes, and recipes (repair this machine after a session notice, propose a skill or a new version of one, follow a proposal, find why a skill isn't installed). It is built into the binary, so it always matches the commands. See [For agents](README.md#for-agents).
- `--json` on every command an agent uses: `whoami`, `sync`, `list` and `doctor` now, as well as `status` and `usage`, and every new command. One JSON document on stdout, with `schema` and `hub` first, and every field always there. With `--json`, a failed command prints `{"error": {"code", "message", "fix", "url", "retryAfter"}}` on stdout, the hub's own code kept (`proposals_off`, `proposal_pending`, `conflict`…), `url`, the web app's page, when only a person can do it, and `retryAfter`, the seconds to wait, for a rate limit. Without `--json`, an error shows in the look of the other commands: what failed, the fix, the link.
- Exit codes: 2 for an unknown command, flag or argument, 3 when there is no usable sign-in, 4 when only a person can do it in the web app or the role doesn't allow it. 1 stays for any other failure.
- The workspace, as the person sees it with their role: `plugins`, `plugin show <name>` (skills with their review and description, versions), `plugin create <name>`, `skill show <plugin>/<skill>` (SKILL.md and its files), `reviews <plugin> [--version]` (each finding with its file and line), `unused`, `members`, `health`, `audit` (admins and owners), and `usage --workspace` (admins and owners).
- Drafts and proposals: `draft save <folder>` saves a skill folder as the person's private draft, `propose <folder|draft> --plugin <name> [--replaces <skill>]` proposes it to a plugin's maintainers and prints the link where a person reviews it, with the hub's warnings on its description, then `proposals [--all]` (also `draft list`; accepted drafts show for 30 days), `draft show` (with what the review found), `withdraw` and `draft delete`. Both name the workspace the draft went to. A hub without a scanner says its safety checks are off. A folder is read with the hub's own limits; a symlink, a binary file or a path the hub refuses refuses the whole folder, hidden files are left out, and nothing is read outside it. See [Drafts and proposals](README.md#drafts-and-proposals).
- `sync` writes the agent skill `use-line-lx` for Codex and pi, stamped as the hub's plugins are, under the bundle's name: it tells an agent to run `line-lx guide`. Claude Code gets it from the hub's `line-lx` plugin. `status` and `list` show it as `line-lx`, and as modified when its SKILL.md was changed here; `doctor` warns, and `sync` puts it back.

### Changed

- When the session notice reports a problem, Claude Code also gives the agent one line, line-lx's own fixed text: it can fix it itself with `line-lx doctor --json`, then `line-lx sync --json`. Names and changelogs from the workspace still never reach the model, and the line the hub's hook passes on still starts with `{"systemMessage":`.
- What only a person can do stays in the web app: when the hub refuses it to line-lx's sign-in, line-lx says so with the web app's link, and exits 4.
- A sign-in that is missing or refused exits 3, not 1.
- `line-lx --help` groups the commands: this machine, the workspace, drafts and proposals, agents and hooks.

## [0.4.5] - 2026-11-30

### Added

- `login` and `setup` sign you in with a code on a machine whose browser is elsewhere, such as one reached over SSH (OAuth device authorization, RFC 8628). They show the hub's `/device` page and a code (`WDJB-MJHT`): open the page on any device, enter the code and approve. line-lx asks the hub every 5 seconds (5 more each time the hub says to slow down), and stops when you approve, deny, or the code expires after 10 minutes. It does so over SSH (`SSH_CONNECTION` or `SSH_TTY`), on Linux without a display, or with `--device`, and replaces the `ssh -N -L` advice. Each sign-in registers its own client, named `line-lx on <hostname>`, which the approval page shows. The page and the hub's device endpoint must be on the hub's own address, or line-lx refuses them, and it never prints a link with the code in it. A hub without code sign-in gets the browser sign-in, as before. Once approved, the sign-in is kept as a browser one is: saved, the hub remembered, the previous sign-in revoked. See [Sign in from a remote machine](README.md#sign-in-from-a-remote-machine).

## [0.4.4] - 2026-11-30

### Changed

- The cloud hub moved to `https://app.line-lx.com`, and line-lx uses it by default. A machine whose config still names the hub's former address, `https://metro-lx-moqastudio-e1425ede.koyeb.app` (every `login` before saved it), now uses the new one. Its sign-in there can't be used at the new address and is never sent to it: every command says the hub moved and to run `line-lx login`, and `login` and `logout` forget the former sign-in (`logout` says so, and points the config at the new address). Its refresh token can't be revoked: the former address answers 410 to everything but a browser. `list` and `status` say the hub moved, not only that you're not signed in. The former address given by hand, in `--hub` or `LINE_LX_HUB`, is refused with the address to use instead.
- `setup` and `sync` move Claude Code to the new address: the workspace's marketplace at the former address counts as the cloud hub's own, so it is replaced under the same name rather than refused as another marketplace, and its plugins come back from the new address at Claude Code's next start. `auth-header` gives no sign-in to the former address, and says to run `line-lx setup`; so does the session notice, when Claude Code still takes the plugins from there.
- The product is called line-lx: the header of every command, the session notices (`line-lx: …`, `line-lx · notes updated to v1.2.0`), the help and the README.
- The hub's bundle plugin is `line-lx` (the `/line-lx` skill). line-lx takes `metro-lx`, its former name, from a hub that still serves it. Once the hub serves `line-lx`, `setup` and `sync` enable it and drop `metro-lx@metro-<workspace>` from Claude Code's settings. A `metro-lx` you had turned off isn't carried over: `line-lx` is turned on, as for any first connection. `status` shows one bundle when Claude Code holds both for a while. `status`, `usage`, `notice` and `report-usage` treat either as the bundle. The marketplace keeps its name, `metro-<workspace>`.
- A hub that refuses OAuth discovery with a reason (a 410 from a retired address) has its reason shown, not only its status code.

### Fixed

- `sync` updates the Claude Code plugins behind the hub's latest version, instead of leaving them to Claude Code's next start while `list` still showed "update available". For each plugin turned on whose version isn't the hub's latest, it refreshes the hub's marketplace, then runs `claude plugin update`, and shows each update with its versions (`posthog-dev-kit  v1.3.0  updated from v1.0.0`) and to restart Claude Code to run them (Claude Code applies an update when it starts). Afterwards `list` shows them up to date. Installs, the refresh and the updates share one 3-minute budget: each call is stopped at its end, and what's left waits for Claude Code's next start, with the reason (the refresh's failure, or a marketplace with nothing newer). Claude Code's row no longer says "it installs new versions itself": it says what Claude Code has once `sync` is done (every plugin turned on at its latest version, how many wait for its next start, or how many the hub gave no version to compare with). With a Claude Code older than 2.1.319, `sync` installs as before and updates nothing.
- Installs and updates read Claude Code's `--json` result, tied to the run by a nonce, so a line printed by anything else can't pass for it. When Claude Code asks to confirm the command that fetches a plugin's archive, line-lx confirms it only when it is its own `auth-header` for an archive on the hub (`--accept-command` with that command's sha256); only when Claude Code reports it unconfirmed (`entry_helper_unconfirmed`); it never passes `-y`, and says which command waits for you otherwise. `--json`, `--accept-command` and the nonce are in every Claude Code from 2.1.319, the version line-lx already needs (checked in its 2.1.319 binary).

## [0.4.3] - 2026-11-23

### Added

- `notice --agent claude-code --workspace <slug>` tells you in Claude Code, when a session starts or resumes, what's wrong with your plugins, with the fix: a sign-in that is missing, expired, from an earlier line-lx or refused by the hub, a Claude Code connection to another hub or a broken one, a sign-in acting in another workspace, a Claude Code older than 2.1.319, a plugin out for a day or more that isn't installed or is behind. One line, the first problem, and how many more. Nothing when all is well. It also tells, once, which plugins were updated since your last session, quoting the first line of their changelog as their publisher's. The hub's `metro-lx` plugin runs it in a session hook. It prints only `{"systemMessage": "…"}`, which Claude Code shows you and never gives Claude, or nothing, and always exits 0. It answers within 1.5 seconds. It never refreshes the sign-in itself: with an expired one, it starts `notice --refresh` as a process of its own, which refreshes it however long the hub takes and records the hub's answer for the next session, so a slow hub can never leave a half-done refresh. It asks the hub what `status` asks, and sends nothing else. It remembers what it told in `notice.json`, in line-lx's config folder, per hub and workspace. See [Session notices](README.md#session-notices).
- `doctor` warns when Claude Code lacks a plugin, or has it in an older version, a day after it came out.

### Changed

- `status` shows what a hook of line-lx's runs as `runs line-lx <command>`.

## [0.4.2] - 2026-11-23

### Added

- `usage` shows your own runs of your workspace's plugins over the last 7 days, or 30 with `--month`: the skills an agent reported it ran, counted as the web app's Usage page counts them. One bar per plugin, in its line's color and in the web app's order, then one per agent. With no runs, it says whether the workspace's agent reporting is off. `--json` prints it in a stable format, documented in the README. It needs a sign-in, and writes nothing.

### Changed

- Every command for people has one look: the metro-lx mark at the top, rows of checks (✓ ok, ✗ failed, ! a warning, · nothing to check) with the fix under each problem, line badges and part chips as in the web app, in 80 columns. Green is kept for what's connected, set up, up to date or ok, and red for what failed. `auth-header` and `report-usage` print as before.
- `status` shows a card per agent, with its connection in the card's top border, and above the cards how many plugins are up to date, counted per plugin and agent. Each plugin has its line's badge, its version, its state and its last update, with its skills and hooks under it. Each skill shows its security review, in the web app's words ("No findings", "To review · 1 medium"…), never cut: a long one goes on at its `·` on the next line. Skills come in the hub's order for every agent. A `metro-lx` behind shows only the hash it has here. Descriptions and hook commands are only in `--json` now. Without the hub, plugins have no badge.
- `list` without the hub's answer says why, in `status`'s words: not signed in, a sign-in the hub refuses, or a hub that didn't answer.
- `doctor` puts the fix under each problem, and ends with how many problems and warnings it found. Its checks and exit code are the same.
- `sync` and `setup` show a row per agent, a spinner on the one they're working on (on a terminal with color only), then the plugins written to Codex and pi: added, updated from which version, or removed. Claude Code's row says whether it installs new versions itself or gets them at its next start. `sync` ends with how long it took.
- `status --json` gives each skill its `review` from the hub: `{ "status", "label", "tone", "counts" }`, or `null`. The schema is still 1.

## [0.4.1] - 2026-11-23

### Changed

- `status` reads like the metro-lx map. Each agent is a terminus, each plugin a line, with the route number and the color the web app gives it, and its skills (●) and hooks (▲) are the stations on it, each shape on its part's pastel. Plugins come in the web app's order, then the ones the hub doesn't have, by name. Claude Code's `metro-lx` takes the interchange ring ◎ and comes last. "up to date" is green, "behind" shows both versions (`v1.0.0 → v1.1.0`), and "not installed", "not in the hub" and "other hub" are grey. Times read as in the web app ("2h ago", "yesterday", then the date). Colors are 24-bit when `COLORTERM` is `truecolor` or `24bit`, else the closest of xterm's 256. Without color, the shapes and words say the same, and the route shows as `(1)`. The output still fits in 80 columns.
- `status --json` gives each plugin its `route` (1 to 6) and `line`, from the hub. Both are `null` with a hub that doesn't give them.

## [0.4.0] - 2026-11-20

### Added

- `status` shows what's connected on this machine. For Claude Code, Codex and pi: whether the agent is connected to the hub, and each plugin it has from the hub, with its version, whether it's behind the hub's latest, when it was installed and last updated, its skills, and its hooks (the usage hook of Claude Code's `metro-lx`). For Claude Code, it also shows when it last fetched the marketplace. It reads Claude Code's own records, `installed_plugins.json` and `known_marketplaces.json`, and line-lx's stamps, then compares them with the hub's `GET /api/me/installed`. Without a sign-in, or without an answer from the hub, it shows what this machine has, and says why. It changes nothing. Names and versions are never cut, a bundle's 12-character version included; only descriptions are, by the columns they take, so a line with Chinese or emoji fits in 80 columns too. `--json` prints the same report in a stable format, documented in the README.

### Fixed

- Text from the hub or `claude` loses its terminal escape sequences whole (CSI, OSC and the others) before line-lx prints it. Before, only the escape character went, and the rest of a sequence, such as `[31m`, was printed.

## [0.3.0] - 2026-11-19

### Added

- `report-usage --agent claude-code --workspace <slug>` reports one use of the workspace's plugins to the hub: the plugin and the version Claude Code installed, the skill or MCP tool, the kind of use, who started it and whether it succeeded. The hub's Claude Code hook runs it while the workspace's agent reporting is on. It sends a name only when it belongs to a plugin Claude Code installed from the workspace's marketplace on the current hub, and a bare skill name only when no other skill or command Claude Code can find has it. It never sends commands, arguments, prompts, paths or session identifiers. It ends within 3 seconds, never retries, and always exits 0.
- `doctor` shows how many usage reports were dropped since when, until one reaches the hub again.

## [0.2.0] - 2026-11-19

### Changed

- line-lx signs in for the hub's API, resource `<hub>/api`, not for its MCP server, `<hub>/mcp`. `login`, `setup` and the token refresh ask for the API, and no longer read the hub's protected resource metadata. This needs a hub that serves the API resource. `auth-header` prints the new token.
- A sign-in from an earlier version is never sent to the hub: commands say to run `line-lx login`, `setup` signs in again, and `doctor` reports it.
- `login` revokes the refresh token of the sign-in it replaces, as `logout` does.
- Claude Code 2.1.319 or later is needed: an older one doesn't install a plugin published after setup by itself. `setup`, `sync` and `doctor` warn when `claude --version` is older, and say to update it.
- line-lx sends `User-Agent: line-lx/<version>` with every request to the hub, so the hub can tell line-lx's own reads of the marketplace from Claude Code's.

### Security

- Built with Go 1.27.4, which fixes GO-2026-6859 in net/http.

### Upgrading

- Run `line-lx login` once after upgrading.

## [0.1.2] - 2026-11-10

### Added

- `auth-header` prints your sign-in as an HTTP header, `{"Authorization":"Bearer <token>"}`: Claude Code runs it to sign in to the hub. It answers only when Claude Code names the marketplace or archive it asks for, and only when that is under the current hub's URL.

### Changed

- Claude Code gets the plugins from the hub's marketplace by itself. `setup` and `sync` connect it once, in its user settings: the hub's marketplace, signed in with `line-lx auth-header` and auto-updated, each of its plugins, enabled, so the first Claude Code session brings them all, and the hub's `metro-lx` plugin, which depends on all the others, so a plugin published later comes when Claude Code auto-updates. `sync` installs anything still missing at once; a plugin it can't install comes at Claude Code's next start. New versions come from Claude Code's auto-update. This needs Claude Code 2.1.238 or later, and a hub that serves `metro-lx`. The first time, the plugins come in a new Claude Code session, because `claude plugin marketplace add` refuses a marketplace whose settings entry has a `headersHelper`.
- `sync` moves Claude Code off the local marketplace that earlier versions wrote, then deletes its folder, `<config dir>/line-lx/claude-code/`. The plugins come back when Claude Code starts again.
- `doctor` checks Claude Code's connection to the hub, in its settings or its managed settings files, the `line-lx` it runs, and its version. `list` shows what Claude Code installed from the hub.
- Claude Code is found by its folder, `~/.claude` or `$CLAUDE_CONFIG_DIR`, as well as by `claude` on the PATH.

### Removed

- line-lx no longer downloads plugins for Claude Code, installs, updates or uninstalls them one by one, or reports their deliveries to the hub.
- The special case for plugins Claude Code also gets from claude.ai (`<plugin>@synced`): Claude Code loads one copy by itself.

## [0.1.1] - 2026-11-09

### Fixed

- `login` and `setup` read the hub's protected resource metadata at its RFC 9728 address, `/.well-known/oauth-protected-resource/mcp`. They failed with a 404 against a real hub.

## [0.1.0] - 2026-11-09

### Added

- `line-lx` commands: `setup`, `login`, `logout`, `whoami`, `sync`, `list` and `doctor`.
- Delivery of a Metro-LX hub's plugins to Claude Code, Codex and pi.
- Signed releases for macOS and Linux, on amd64 and arm64, with SBOMs and build provenance.

[Unreleased]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.7...HEAD
[0.4.7]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.6...v0.4.7
[0.4.6]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.5...v0.4.6
[0.4.5]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.4...v0.4.5
[0.4.4]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.3...v0.4.4
[0.4.3]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/moqa-studio/line-lx-cli/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/moqa-studio/line-lx-cli/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/moqa-studio/line-lx-cli/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/moqa-studio/line-lx-cli/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/moqa-studio/line-lx-cli/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/moqa-studio/line-lx-cli/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/moqa-studio/line-lx-cli/releases/tag/v0.1.0
