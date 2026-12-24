package commands

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newUninstallCmd() *cobra.Command {
	var forceFlag bool
	var keepConfigFlag bool

	cmd := &cobra.Command{
		Use:     "uninstall",
		Aliases: []string{"remove"},
		Short:   "Remove RepoSwarm from this machine",
		Long: `Remove RepoSwarm components from this machine.

For local installations: stops the services, removes the Docker containers and
their data, and deletes the files that RepoSwarm made.
For remote CLI-only setups: removes the CLI binary and config.

It lists first what it removes and what it keeps. Every file that RepoSwarm did
not make stays, and so do your results in ~/.reposwarm/arch-hub. A folder is
removed only when it is empty afterwards. A process that cannot be told to be
RepoSwarm's is left running and named.

Examples:
  reposwarm uninstall                # Interactive removal
  reposwarm uninstall --force        # Skip confirmation
  reposwarm uninstall --keep-config  # Keep config.json and the .env files with keys`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("%w; nothing was removed. Repair ~/.reposwarm/config.json or move it away", err)
			}
			configDir, err := config.ConfigDir()
			if err != nil {
				return err
			}
			installDir := cfg.EffectiveInstallDir()
			if !filepath.IsAbs(installDir) {
				if !bootstrap.IsOurInstall(installDir) {
					return fmt.Errorf("the config names the install folder %q, and there is no install there seen from here; nothing was removed. Run this command in the folder where you ran 'reposwarm new --local'", installDir)
				}
				if installDir, err = filepath.Abs(installDir); err != nil {
					return err
				}
			}

			bsCfg := toBsConfig(cfg)
			plan := bootstrap.PlanRemoval(installDir, configDir, keepConfigFlag, bsCfg)
			var stop []*bootstrap.ServiceProcess
			keep := plan.Kept
			if _, err := os.Stat(installDir); err == nil && cfg.InstallDir != "" && !plan.Local() {
				keep = append(keep, "no RepoSwarm install was found in "+installDir)
			}
			for _, service := range bootstrap.SourceServices {
				if p := bootstrap.FindService(installDir, service, bsCfg); p != nil && p.Ours {
					stop = append(stop, p)
				} else if p != nil {
					keep = append(keep, p.LeftAlone())
				}
				keep = append(keep, bootstrap.Strays(installDir, service, bsCfg)...)
			}
			binPath, binErr := os.Executable()
			if binErr == nil {
				binPath, binErr = filepath.EvalSymlinks(binPath)
			}

			var remove []string
			for _, p := range stop {
				remove = append(remove, fmt.Sprintf("Service: stop the %s, %s", p.Service, p))
			}
			if plan.Stack && len(plan.Added) > 0 {
				remove = append(remove, "Docker: RepoSwarm's containers; all data stays")
			} else if plan.Stack {
				remove = append(remove, fmt.Sprintf("Docker: the containers and data (Temporal history, database tables) of %s", filepath.Join(installDir, config.ComposeSubDir, "docker-compose.yml")))
			}
			for _, dir := range plan.Clones {
				remove = append(remove, fmt.Sprintf("Service folder: %s (RepoSwarm's clone, with what npm or pip installed and its .env)", dir))
			}
			for _, path := range plan.Files {
				remove = append(remove, "File: "+path)
			}
			if binErr == nil {
				remove = append(remove, "CLI binary: "+binPath)
			}

			if flagJSON {
				return output.JSON(map[string]any{
					"installDir":  installDir,
					"isLocal":     plan.Local(),
					"wouldRemove": remove,
					"wouldKeep":   append([]string{}, keep...),
				})
			}

			output.F.Section("RepoSwarm Uninstall")
			fmt.Println()

			if plan.Local() {
				fmt.Printf("  Installation type: %s\n", output.Bold("Local (full stack)"))
				fmt.Printf("  Install directory: %s\n", installDir)
			} else {
				fmt.Printf("  Installation type: %s\n", output.Bold("CLI only (remote)"))
				output.F.Warning("This will only remove the CLI binary and config.")
				output.F.Info("The API server, workers, and data on the remote host are NOT affected.")
				output.F.Info("To fully remove a remote installation, SSH into the server and run 'reposwarm uninstall' there.")
			}

			fmt.Println()
			output.F.Section("Will Remove")
			fmt.Println()
			for _, line := range remove {
				fmt.Printf("  • %s\n", line)
			}
			fmt.Println()
			if len(keep) > 0 {
				output.F.Section("Will Keep")
				fmt.Println()
				for _, line := range keep {
					fmt.Printf("  • %s\n", line)
				}
				fmt.Println()
			}

			if !forceFlag && !flagAgent {
				reader := bufio.NewReader(os.Stdin)
				fmt.Printf("  %s Type 'yes' to confirm: ", output.Red("⚠ This cannot be undone."))
				answer, _ := reader.ReadString('\n')
				answer = strings.TrimSpace(answer)
				if answer != "yes" {
					fmt.Println()
					output.F.Info("Uninstall cancelled.")
					return nil
				}
			}

			fmt.Println()

			var problems []string
			step := func(name string, do func() []error) {
				fmt.Printf("  %s... ", name)
				mark := output.Green("done")
				for _, err := range do() {
					if err != nil {
						problems = append(problems, err.Error())
						mark = output.Yellow("partial")
					}
				}
				fmt.Println(mark)
			}
			for _, p := range stop {
				step("Stopping the "+p.Service, func() []error { return []error{p.Stop(func(line string) { fmt.Printf("\n    %s ", line) })} })
			}
			if plan.Stack {
				step("Removing the Docker containers and data", func() []error { return []error{bootstrap.RemoveStack(installDir)} })
			}
			step("Removing files", plan.Remove)

			if binErr == nil {
				fmt.Printf("  Removing CLI binary (%s)... ", binPath)
				// Linux and macOS can unlink a program that runs.
				if err := os.Remove(binPath); err != nil {
					fmt.Println(output.Yellow("manual"))
					fmt.Printf("\n  Remove manually: %s\n", output.Cyan(fmt.Sprintf("sudo rm %s", binPath)))
				} else {
					fmt.Println(output.Green("done"))
				}
			}

			fmt.Println()
			if len(problems) > 0 {
				output.F.Warning(fmt.Sprintf("Completed with %d warning(s):", len(problems)))
				for _, p := range problems {
					fmt.Printf("  • %s\n", p)
				}
				fmt.Println()
			} else {
				output.Successf("RepoSwarm has been removed.")
				if len(keep) > 0 {
					output.F.Info("What is listed under Will Keep is still there.")
				}
			}

			if keepConfigFlag {
				output.F.Info("Config kept at " + filepath.Join(configDir, "config.json") + " (use for reinstall)")
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&forceFlag, "force", false, "Skip confirmation prompt")
	cmd.Flags().BoolVar(&keepConfigFlag, "keep-config", false, "Keep config.json and the .env files with keys")
	return cmd
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
