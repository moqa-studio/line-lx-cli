// Command line-lx puts a company's agent plugins on a developer's machine, and lets the person's agent use their
// company's Line-LX workspace.
//
// It asks the line-lx hub what this person should have, fetches it and writes it for Codex and pi, and connects
// Claude Code to the hub, which then gets it by itself. It moves files; the hub makes every decision: it never
// translates formats or decides permissions. An agent drives it with --json (`line-lx guide` is its reference), as
// the person, with their role: it reads the workspace and proposes skills, and the hub keeps every trust decision
// (accepting, publishing, people, settings) for people, in the web app.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// version is set at release time with -ldflags "-X main.version=…".
var version = "dev"

// errSilent marks a failure whose details were already printed: exit 1, say nothing more.
type errSilent struct{}

func (errSilent) Error() string { return "" }

// noArgs and exactArgs refuse other arguments as a usage error (exit 2), with what the command takes.
func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageErrorf("%s takes no argument, and got %q", cmd.CommandPath(), args[0])
	}
	return nil
}

func exactArgs(what string) cobra.PositionalArgs {
	n := len(strings.Fields(what))
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != n {
			return usageErrorf("%s takes %s", cmd.CommandPath(), what)
		}
		return nil
	}
}

// group is a command that only holds others: alone, it shows its help; with an unknown subcommand, it's a usage error.
func group(use, short string, subs ...*cobra.Command) *cobra.Command {
	g := &cobra.Command{Use: use, Short: short, Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageErrorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		}}
	g.AddCommand(subs...)
	return g
}

// proposalsCmd is `proposals`, or `draft list`: the same list, accepted drafts of the last 30 days unless --all.
func proposalsCmd(use, short string) *cobra.Command {
	var all bool
	cmd := withJSON(&cobra.Command{Use: use, Short: short, Args: noArgs, RunE: func(*cobra.Command, []string) error { return runProposals(all) }})
	cmd.Flags().BoolVar(&all, "all", false, "also the drafts accepted over 30 days ago")
	return cmd
}

// withJSON gives a command its --json flag.
func withJSON(cmd *cobra.Command) *cobra.Command {
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print one JSON document, in the format `line-lx guide` documents")
	return cmd
}

func main() {
	screenWidth = widthOf(os.Stdout)
	root := &cobra.Command{
		Use:           "line-lx",
		Short:         "Put your company's agent plugins on this machine, and use your Line-LX workspace",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.AddGroup(
		&cobra.Group{ID: "machine", Title: "This machine:"},
		&cobra.Group{ID: "workspace", Title: "Your workspace:"},
		&cobra.Group{ID: "drafts", Title: "Drafts and proposals:"},
		&cobra.Group{ID: "agents", Title: "For agents and hooks:"},
	)
	in := func(id string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = id
			root.AddCommand(c)
		}
	}

	var hubFlag string
	var deviceFlag bool
	const deviceHelp = "sign in with a code on any device, not in this machine's browser (the default over SSH)"
	login := &cobra.Command{
		Use:   "login",
		Short: "Sign in to the line-lx hub in your browser, or with a code from a remote machine",
		Args:  noArgs,
		RunE:  func(*cobra.Command, []string) error { return runLogin(hubFlag, deviceFlag) },
	}
	login.Flags().StringVar(&hubFlag, "hub", "", "the line-lx hub's URL (remembered for the next commands)")
	login.Flags().BoolVar(&deviceFlag, "device", false, deviceHelp)

	setup := &cobra.Command{
		Use:   "setup",
		Short: "Sign in if needed, then put your org's plugins in every agent on this machine",
		Args:  noArgs,
		RunE:  func(*cobra.Command, []string) error { return runSetup(hubFlag, deviceFlag) },
	}
	setup.Flags().StringVar(&hubFlag, "hub", "", "the line-lx hub's URL (remembered for the next commands)")
	setup.Flags().BoolVar(&deviceFlag, "device", false, deviceHelp)

	// The hub's hook runs it after each use: whatever its flags, arguments or input, it exits 0.
	var agentFlag, workspaceFlag string
	reportUsage := &cobra.Command{
		Use:                "report-usage",
		Short:              "Report one use of your org's plugins to the hub: what the hub's Claude Code hook runs",
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReportUsage(agentFlag, workspaceFlag, cmd.InOrStdin())
		},
	}
	reportUsage.Flags().StringVar(&agentFlag, "agent", "", "the agent that ran it: claude-code")
	reportUsage.Flags().StringVar(&workspaceFlag, "workspace", "", "the workspace's slug")

	// The hub's session hook runs it when a session starts: it prints one JSON object or nothing, and exits 0.
	var noticeAgent, noticeWorkspace string
	var noticeRefresh bool
	noticeCmd := &cobra.Command{
		Use:                "notice",
		Short:              "Say in Claude Code when your plugins have a problem, or were updated: what the hub's session hook runs",
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runNotice(noticeAgent, noticeWorkspace, noticeRefresh, cmd.OutOrStdout())
		},
	}
	noticeCmd.Flags().StringVar(&noticeAgent, "agent", "", "the agent whose session starts: claude-code")
	noticeCmd.Flags().StringVar(&noticeWorkspace, "workspace", "", "the workspace's slug")
	// What the notice starts on its own to refresh an expired sign-in, so the hook never holds a refresh.
	noticeCmd.Flags().BoolVar(&noticeRefresh, "refresh", false, "refresh the sign-in and record the hub's answer for the next session")
	_ = noticeCmd.Flags().MarkHidden("refresh")

	var monthFlag, wholeWorkspace bool
	usage := withJSON(&cobra.Command{
		Use:   "usage",
		Short: "Show your own runs of your org's plugins over the last 7 days, or the workspace's (admins)",
		Args:  noArgs,
		RunE:  func(*cobra.Command, []string) error { return runUsage(monthFlag, wholeWorkspace) },
	})
	usage.Flags().BoolVar(&monthFlag, "month", false, "the last 30 days")
	usage.Flags().BoolVar(&wholeWorkspace, "workspace", false, "the workspace's runs, not only yours (admins and owners)")

	simple := func(use, short string, run func() error) *cobra.Command {
		return withJSON(&cobra.Command{Use: use, Short: short, Args: noArgs, RunE: func(*cobra.Command, []string) error { return run() }})
	}
	in("machine",
		setup,
		login,
		&cobra.Command{Use: "logout", Short: "Forget this machine's sign-in to the line-lx hub", Args: noArgs,
			RunE: func(*cobra.Command, []string) error { return runLogout() }},
		simple("whoami", "Show who you are signed in as", runWhoami),
		simple("sync", "Write your org's plugins to every agent on this machine", runSync),
		simple("list", "List the plugins installed here, per agent", runList),
		simple("status", "Show what each agent here has from the hub, and whether it's behind", runStatus),
		simple("doctor", "Check the line-lx hub, your sign-in and each agent", runDoctor),
		usage,
	)

	// The workspace.
	var describeFlag string
	create := withJSON(&cobra.Command{Use: "create <name>", Short: "Create a plugin that you maintain", Args: exactArgs("<name>"),
		RunE: func(_ *cobra.Command, args []string) error { return runPluginCreate(args[0], describeFlag) }})
	create.Flags().StringVar(&describeFlag, "description", "", "what the plugin is for, in a sentence")
	var versionFlag string
	reviews := withJSON(&cobra.Command{Use: "reviews <plugin>", Short: "Show the security review of a plugin's latest version, or of --version",
		Args: exactArgs("<plugin>"), RunE: func(_ *cobra.Command, args []string) error { return runReviews(args[0], versionFlag) }})
	reviews.Flags().StringVar(&versionFlag, "version", "", "the version to show, such as 1.2.0")
	var auditLimit int
	var auditBefore string
	audit := withJSON(&cobra.Command{Use: "audit", Short: "Show the workspace's audit log, newest first (admins and owners)", Args: noArgs,
		RunE: func(*cobra.Command, []string) error { return runAudit(auditLimit, auditBefore) }})
	audit.Flags().IntVar(&auditLimit, "limit", 30, "how many entries, at most 200")
	audit.Flags().StringVar(&auditBefore, "before", "", "only entries before this time, for the next page")
	in("workspace",
		simple("plugins", "List your workspace's plugins", runPlugins),
		group("plugin", "Show or create a plugin",
			withJSON(&cobra.Command{Use: "show <name>", Short: "Show a plugin: its skills with their review, and its versions", Args: exactArgs("<name>"),
				RunE: func(_ *cobra.Command, args []string) error { return runPluginShow(args[0]) }}),
			create,
		),
		group("skill", "Show a skill",
			withJSON(&cobra.Command{Use: "show <plugin>/<skill>", Short: "Show a skill: its SKILL.md and its files", Args: exactArgs("<plugin>/<skill>"),
				RunE: func(_ *cobra.Command, args []string) error { return runSkillShow(args[0]) }}),
		),
		reviews,
		simple("unused", "Show the published skills that didn't run in 30 days, in the plugins you maintain", runUnused),
		simple("members", "List your workspace's people", runMembers),
		audit,
		simple("health", "Show how each person's agents keep up, from the hub (admins: everyone)", runHealth),
	)

	// Drafts and proposals.
	var pluginFlag, replacesFlag string
	propose := withJSON(&cobra.Command{Use: "propose <folder|draft>", Short: "Propose a skill to a plugin's maintainers: a new skill, or a new version of one",
		Args: exactArgs("<folder|draft>"), RunE: func(_ *cobra.Command, args []string) error { return runPropose(args[0], pluginFlag, replacesFlag) }})
	propose.Flags().StringVar(&pluginFlag, "plugin", "", "the plugin to propose it to (required)")
	propose.Flags().StringVar(&replacesFlag, "replaces", "", "the plugin's skill it is a new version of")
	_ = propose.MarkFlagRequired("plugin")
	in("drafts",
		group("draft", "Save, list, show or delete your private skill drafts",
			withJSON(&cobra.Command{Use: "save <folder>", Short: "Save a skill folder as your private draft: created, or updated by name", Args: exactArgs("<folder>"),
				RunE: func(_ *cobra.Command, args []string) error { return runDraftSave(args[0]) }}),
			proposalsCmd("list", "List your drafts and proposals"),
			withJSON(&cobra.Command{Use: "show <name>", Short: "Show a draft: where it stands, its SKILL.md and its files", Args: exactArgs("<name>"),
				RunE: func(_ *cobra.Command, args []string) error { return runDraftShow(args[0]) }}),
			withJSON(&cobra.Command{Use: "delete <name>", Short: "Delete one of your drafts", Args: exactArgs("<name>"),
				RunE: func(_ *cobra.Command, args []string) error { return runDraftDelete(args[0]) }}),
		),
		propose,
		proposalsCmd("proposals", "List your drafts and proposals, with their status, decision and review"),
		withJSON(&cobra.Command{Use: "withdraw <name>", Short: "Take a proposal back: it becomes a private draft again", Args: exactArgs("<name>"),
			RunE: func(_ *cobra.Command, args []string) error { return runWithdraw(args[0]) }}),
	)

	in("agents",
		&cobra.Command{Use: "guide", Short: "Print the agent's guide to line-lx: every command, its JSON, its errors (Markdown)", Args: noArgs,
			RunE: func(*cobra.Command, []string) error { return runGuide() }},
		&cobra.Command{Use: "auth-header", Short: "Print your sign-in as an HTTP header: what Claude Code runs to sign in to the hub", Args: noArgs,
			RunE: func(*cobra.Command, []string) error { return runAuthHeader() }},
		reportUsage,
		noticeCmd,
	)
	root.SetHelpCommandGroupID("agents")
	root.SetCompletionCommandGroupID("agents")

	if err := root.Execute(); err != nil {
		if strings.HasPrefix(err.Error(), "unknown command") || strings.HasPrefix(err.Error(), "required flag") {
			err = usageError{err}
		}
		os.Exit(fail(err, jsonWanted(os.Args[1:])))
	}
}

// runGuide prints the agent's guide, as built into this line-lx.
func runGuide() error {
	_, err := fmt.Print(strings.ReplaceAll(guide, "{{version}}", version))
	return err
}
