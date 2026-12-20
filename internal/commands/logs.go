package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newLogsCmd() *cobra.Command {
	var tail bool
	var lines int
	var since string

	cmd := &cobra.Command{
		Use:   "logs [service]",
		Short: "View service logs via API",
		Long: `View logs for a RepoSwarm service.

Available services: api, worker, temporal, ui

If no service is specified, shows logs from all services.`,
		Args: friendlyMaxArgs(1, "reposwarm logs [service]\n\nServices: api, worker, temporal, ui\n\nExample:\n  reposwarm logs worker -n 100"),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Check for Docker install — use docker compose logs directly
			cfg, _ := config.Load()
			if cfg != nil && (cfg.IsDockerInstall() || bootstrap.IsDockerInstall(cfg.EffectiveInstallDir())) {
				return showDockerLogs(cfg.EffectiveInstallDir(), args, lines, tail, since)
			}

			client, err := getClient()
			if err != nil {
				return err
			}

			services := []string{"api", "worker", "temporal", "ui"}
			if len(args) > 0 {
				svc := args[0]
				valid := false
				for _, s := range services {
					if s == svc {
						valid = true
						break
					}
				}
				if !valid {
					return fmt.Errorf("invalid service: %s (must be one of: api, worker, temporal, ui)", svc)
				}
				services = []string{svc}
			}

			if tail {
				// Follow mode: poll every 2s
				return followLogs(client, services, lines, func() bool {
					time.Sleep(2 * time.Second)
					return true
				})
			}

			// Non-follow: single fetch
			readCount := 0
			var lastErr error
			for _, svc := range services {
				var resp struct {
					Service string   `json:"service"`
					LogFile *string  `json:"logFile"`
					Lines   []string `json:"lines"`
					Total   int      `json:"total"`
				}
				path := fmt.Sprintf("/services/%s/logs?lines=%d", svc, lines)
				if err := client.Get(ctx(), path, &resp); err != nil {
					if !flagJSON {
						output.F.Warning(fmt.Sprintf("Error reading %s logs: %v", svc, err))
					}
					lastErr = err
					continue
				}
				readCount++

				if flagJSON {
					output.JSON(resp)
					continue
				}

				if len(resp.Lines) == 0 {
					continue
				}

				output.F.Section(fmt.Sprintf("%s logs (%d lines)", svc, len(resp.Lines)))
				for _, l := range resp.Lines {
					fmt.Printf("  %s\n", l)
				}
				output.F.Println()
			}

			// Some services may be down while others answer; that is not a
			// failure. Not one answer is.
			if readCount == 0 {
				return fmt.Errorf("no logs could be read (%s): %w", strings.Join(services, ", "), lastErr)
			}
			return nil
		},
	}

	cmd.Flags().BoolVarP(&tail, "follow", "f", false, "Follow/stream logs")
	cmd.Flags().IntVarP(&lines, "tail", "n", 200, "Number of lines to show from end of logs")
	cmd.Flags().IntVar(&lines, "lines", 200, "Number of lines (alias for --tail)")
	cmd.Flags().MarkHidden("lines")
	cmd.Flags().StringVar(&since, "since", "", "Show logs since timestamp (e.g., 30m, 1h) for Docker installs")
	return cmd
}

// followLogs prints the services' logs round after round, for as long as
// wait says to go on. Each round prints only the lines that are new since
// the round before. When the first round can read no service it returns
// the error: there is nothing to follow.
func followLogs(client *api.Client, services []string, lines int, wait func() bool) error {
	shown := map[string]int{} // per service: the file's line count when last printed
	for first := true; ; first = false {
		readCount := 0
		var lastErr error
		for _, svc := range services {
			var resp struct {
				Service string   `json:"service"`
				Lines   []string `json:"lines"`
				Total   int      `json:"total"`
			}
			path := fmt.Sprintf("/services/%s/logs?lines=%d", svc, lines)
			if err := client.Get(ctx(), path, &resp); err != nil {
				lastErr = err
				continue
			}
			readCount++
			for _, l := range newLogLines(resp.Lines, resp.Total, shown[svc]) {
				if len(services) > 1 {
					fmt.Printf("[%s] %s\n", output.Cyan(svc), l)
				} else {
					fmt.Println(l)
				}
			}
			shown[svc] = resp.Total
		}
		if first && readCount == 0 {
			return fmt.Errorf("no logs could be read (%s): %w", strings.Join(services, ", "), lastErr)
		}
		if !wait() {
			return nil
		}
	}
}

// newLogLines returns the lines of tail that were not printed yet. tail is
// the end of a log file that has total lines now and had shown lines when
// it was last printed. A file that got shorter is a new file: all of tail.
//
// shortcut: a file replaced by a longer one between two rounds looks like
// growth, so only its last lines are printed; upgrade when the API sends a
// file identity or an offset.
func newLogLines(tail []string, total, shown int) []string {
	added := total - shown
	if added < 0 || added > len(tail) {
		return tail
	}
	return tail[len(tail)-added:]
}

func showDockerLogs(installDir string, args []string, lines int, tail bool, since string) error {
	composeDir := filepath.Join(installDir, config.ComposeSubDir)
	if _, err := os.Stat(filepath.Join(composeDir, "docker-compose.yml")); err != nil {
		return fmt.Errorf("docker-compose.yml not found at %s", composeDir)
	}

	cmdArgs := []string{"compose", "logs"}

	// If --since is provided, use it; otherwise use --tail
	if since != "" {
		cmdArgs = append(cmdArgs, "--since", since)
	} else {
		cmdArgs = append(cmdArgs, "--tail", strconv.Itoa(lines))
	}

	if tail {
		cmdArgs = append(cmdArgs, "-f")
	}
	if len(args) > 0 {
		cmdArgs = append(cmdArgs, args[0])
	}

	cmd := exec.Command("docker", cmdArgs...)
	cmd.Dir = composeDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
