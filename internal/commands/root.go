// Package commands defines all CLI commands.
package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

var (
	flagJSON     bool
	flagAgent    bool
	flagAPIUrl   string
	flagAPIToken string
	flagVerbose  bool
)

// NewRootCmd creates the root cobra command with all subcommands.
func NewRootCmd(version string) *cobra.Command {
	root := &cobra.Command{
		Use:   "reposwarm",
		Short: "CLI for RepoSwarm — AI-powered multi-repo architecture discovery",
		Long: fmt.Sprintf("RepoSwarm CLI v%s", version) + `
Provides command-line access to the RepoSwarm platform.
Discover repositories, trigger investigations, browse results, and manage prompts.

Get started:
  reposwarm new                    Bootstrap a new local installation
  reposwarm config init            Set up API connection
  reposwarm status                 Check connection and services
  reposwarm doctor                 Diagnose installation health
  reposwarm repos list             List tracked repositories
  reposwarm results list           Browse investigation results`,
		Version: version,
		PersistentPostRun: func(cmd *cobra.Command, args []string) {
			// Don't print hint for version, help, completion, or JSON mode
			name := cmd.Name()
			if name == "version" || name == "help" || name == "completion" || flagJSON {
				return
			}
			output.F.Finish()
		},
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			output.InitFormatter(!flagAgent)
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.Flags().BoolP("version", "v", false, "Print version")
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "Output as JSON")
	root.PersistentFlags().BoolVar(&flagAgent, "for-agent", false, "Plain text output for agents/scripts")
	root.PersistentFlags().StringVar(&flagAPIUrl, "api-url", "", "API server URL (overrides config)")
	root.PersistentFlags().StringVar(&flagAPIToken, "api-token", "", "API bearer token (overrides config)")
	root.PersistentFlags().BoolVar(&flagVerbose, "verbose", false, "Show debug info")

	// Setup & diagnostics
	root.AddCommand(newNewCmd())
	root.AddCommand(newDoctorCmd(version))
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version number",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("reposwarm version %s\n", version)
		},
	})
	root.AddCommand(newStatusCmd())
	root.AddCommand(newConfigCmd())
	root.AddCommand(newUpgradeCmd(version))
	root.AddCommand(newChangelogCmd(version))
	root.AddCommand(newUninstallCmd())
	root.AddCommand(newTeardownCmd())
	root.AddCommand(newTunnelCmd())
	root.AddCommand(newShowCmd())
	root.AddCommand(newURLCmd())

	// Repos (includes discover as subcommand)
	root.AddCommand(newReposCmd())

	// Top-level discover alias (convenience shortcut for 'repos discover')
	discoverAlias := newDiscoverCmd()
	discoverAlias.Short = "Auto-discover repositories (alias for 'repos discover')"
	root.AddCommand(discoverAlias)

	// Workflows (includes watch as subcommand)
	root.AddCommand(newWorkflowsCmd())
	root.AddCommand(newDashboardCmd())
	root.AddCommand(newErrorsCmd())
	root.AddCommand(newInvestigateCmd())
	root.AddCommand(newLogsCmd())
	root.AddCommand(newWorkersCmd())
	root.AddCommand(newPreflightCmd())
	root.AddCommand(newServicesCmd())
	root.AddCommand(newRestartCmd())
	root.AddCommand(newStopCmd())
	root.AddCommand(newStartCmd())
	root.AddCommand(newDebugLogsCmd())

	// Results (includes diff, report as subcommands; show→sections)
	root.AddCommand(newResultsCmd())

	// Prompts
	root.AddCommand(newPromptsCmd())

	// AI Assistant
	root.AddCommand(newAskCmd())

	// Cobra adds "completion" at Execute; add it now so the rule covers it.
	root.InitDefaultCompletionCmd()
	requireKnownSubcommands(root)

	return root
}



// getClient creates an API client from config + flag overrides.
func getClient() (*api.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}

	url := cfg.APIUrl
	token := cfg.APIToken
	if flagAPIUrl != "" {
		url = flagAPIUrl
	}
	if flagAPIToken != "" {
		token = flagAPIToken
	}

	if url == "" {
		return nil, fmt.Errorf("no API URL configured: run 'reposwarm config init' or pass --api-url")
	}
	if token == "" {
		return nil, fmt.Errorf("no API token configured: run 'reposwarm config init' or pass --api-token")
	}

	return api.New(url, token), nil
}

// ctx returns a background context.
func ctx() context.Context {
	return context.Background()
}

// Execute runs the root command.
func Execute(version string) {
	root := NewRootCmd(version)
	if err := root.Execute(); err != nil {
		printError(err)
		os.Exit(1)
	}
}

// printError reports a failed command. With --json it prints one object,
// {"success": false, "error": ..., "status": <HTTP code when the API
// answered>}, on stdout like the commands' own JSON error answers, unless
// the command already printed its own JSON there.
func printError(err error) {
	msg := err.Error()
	if (flagJSON || jsonAsked(os.Args[1:])) && !output.JSONWritten {
		out := map[string]any{"success": false, "error": msg}
		var he *api.HTTPError
		if errors.As(err, &he) {
			out["status"] = he.StatusCode
		}
		_ = output.JSONLine(out)
		return
	}
	// Friendly arg errors (from friendlyExactArgs etc.) start with 💡
	// Print them directly to stderr without an extra ERROR prefix
	if len(msg) > 0 && msg[0] == 0xF0 { // UTF-8 start of emoji
		fmt.Fprintln(os.Stderr, msg)
	} else {
		output.F.Error(msg)
	}
}

// jsonAsked reports a --json in args, for a usage error (unknown command
// or flag) that cobra raises before it parses --json. A value is read as
// pflag reads a bool flag: strconv.ParseBool; the last one wins.
func jsonAsked(args []string) bool {
	asked := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" {
			asked = true
		} else if v, ok := strings.CutPrefix(a, "--json="); ok {
			b, err := strconv.ParseBool(v)
			asked = err == nil && b
		}
	}
	return asked
}
