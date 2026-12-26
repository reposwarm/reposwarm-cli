package commands

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage CLI configuration",
	}
	cmd.AddCommand(newConfigInitCmd())
	cmd.AddCommand(newConfigShowCmd())
	cmd.AddCommand(newConfigWorkerEnvCmd())
	cmd.AddCommand(newConfigSetCmd())
	cmd.AddCommand(newConfigServerCmd())
	cmd.AddCommand(newConfigServerSetCmd())
	cmd.AddCommand(newConfigProviderCmd())
	cmd.AddCommand(newConfigModelCmd())
	cmd.AddCommand(newConfigGitCmd())
	cmd.AddCommand(newConfigArchHubCmd())
	return cmd
}

func newConfigInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Interactive setup wizard",
		Long: `Set up API URL and token interactively. Tests the connection before saving.

On a machine that is set up, Enter keeps the saved value, and every other
setting stays. A new URL needs its token typed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// The file as it is on disk: REPOSWARM_API_URL and
			// REPOSWARM_API_TOKEN are for one run and must not be saved.
			cfg, err := config.LoadFile()
			if err != nil {
				path, _ := config.ConfigPath()
				return fmt.Errorf("%w; nothing was changed. Repair %s, or move it away to start anew, then run 'reposwarm config init' again", err, path)
			}

			F := output.F
			F.Section("RepoSwarm CLI Setup")

			apiURL, token, err := askConnection(bufio.NewReader(os.Stdin), cfg)
			if err != nil {
				return err
			}

			F.Info(fmt.Sprintf("Testing connection to %s...", config.RedactURL(apiURL)))
			client := api.New(apiURL, token)
			health, err := client.Health(ctx())
			if err != nil {
				return fmt.Errorf("connection test failed: %w", err)
			}

			F.Success(fmt.Sprintf("Connected to RepoSwarm API %s (%s)", health.Version, health.Status))

			if err := config.SaveConnection(apiURL, token); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			path, _ := config.ConfigPath()
			F.Success(fmt.Sprintf("Config saved to %s", path))
			F.Println()
			return nil
		},
	}
}

// askConnection asks for the API URL and token. Enter keeps the saved one; the
// end of the input is an error.
func askConnection(reader *bufio.Reader, saved *config.Config) (apiURL, token string, err error) {
	savedURL := orDefault(saved.APIUrl, config.DefaultConfig().APIUrl)
	fmt.Printf("  API URL [%s]: ", config.RedactURL(savedURL))
	apiURL, err = typedLine(reader)
	if err != nil {
		return "", "", err
	}
	apiURL = orDefault(apiURL, savedURL)

	prompt, savedToken := "  API Token: ", ""
	if saved.APIToken != "" && apiURL == savedURL { // it is not for another server
		savedToken = saved.APIToken
		prompt = fmt.Sprintf("  API Token [%s, Enter keeps it]: ", config.MaskedToken(savedToken))
	}
	for {
		fmt.Print(prompt)
		if token, err = typedLine(reader); err != nil {
			return "", "", err
		}
		if token = orDefault(token, savedToken); token != "" {
			return apiURL, token, nil
		}
		output.F.Warning("API token is required — paste your token and press Enter")
	}
}

// typedLine reads one line. A last line without a line break counts too.
func typedLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	line = strings.TrimSpace(line)
	if err != nil && line == "" {
		fmt.Println()
		return "", fmt.Errorf("no input: nothing was changed. Run it in a terminal, or use 'reposwarm config set apiUrl <url>' and 'reposwarm config set apiToken <token>'")
	}
	return line, nil
}

func newConfigShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Display current configuration",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			if flagJSON {
				display := map[string]any{
					"apiUrl":       config.RedactURL(cfg.APIUrl),
					"apiToken":     config.MaskedToken(cfg.APIToken),
					"region":       cfg.Region,
					"defaultModel": cfg.DefaultModel,
					"chunkSize":    cfg.ChunkSize,
					"outputFormat": cfg.OutputFormat,
					"installDir":   cfg.EffectiveInstallDir(),
					"provider":     cfg.ProviderConfig.Provider,
					"authMethod":   cfg.ProviderConfig.BedrockAuth,
					"gitProvider":  cfg.GitProvider,
				}
				// Try to include server config
				client, clientErr := getClient()
				if clientErr == nil {
					var serverCfg api.ConfigResponse
					if err := client.Get(ctx(), "/config", &serverCfg); err == nil {
						display["server"] = serverCfg
						if cfg.EffectiveModel() != serverCfg.DefaultModel && serverCfg.DefaultModel != "" {
							display["modelDrift"] = true
						}
					}
				}
				return output.JSON(display)
			}

			F := output.F
			F.Section("RepoSwarm CLI Configuration")
			F.KeyValue("apiUrl", config.RedactURL(cfg.APIUrl))
			F.KeyValue("apiToken", config.MaskedToken(cfg.APIToken))
			F.KeyValue("region", cfg.Region)
			F.KeyValue("defaultModel", cfg.ModelLabel())
			F.KeyValue("chunkSize", fmt.Sprint(cfg.ChunkSize))
			F.KeyValue("outputFormat", cfg.OutputFormat)
			F.KeyValue("installDir", cfg.EffectiveInstallDir())
			F.Println()

			// Provider config
			F.Section("LLM Provider")
			provider := string(cfg.EffectiveProvider())
			if cfg.ProviderConfig.Provider == "" && cfg.DefaultModel == "" {
				// Nothing configured at all
				F.KeyValue("provider", "(not configured)")
				F.Info("Run: reposwarm config provider setup")
			} else {
				F.KeyValue("provider", provider)
			}
			if cfg.ProviderConfig.Provider == config.ProviderBedrock {
				auth := string(cfg.ProviderConfig.BedrockAuth)
				if auth == "" {
					auth = "iam-role (default)"
				}
				F.KeyValue("authMethod", auth)
				if cfg.ProviderConfig.AWSRegion != "" {
					F.KeyValue("awsRegion", cfg.ProviderConfig.AWSRegion)
				}
			}
			if cfg.ProviderConfig.Provider == config.ProviderLiteLLM {
				if cfg.ProviderConfig.ProxyURL != "" {
					F.KeyValue("proxyUrl", config.RedactURL(cfg.ProviderConfig.ProxyURL))
				}
			}
			if cfg.DefaultModel != "" {
				F.KeyValue("model", cfg.ModelLabel())
			}
			if cfg.ProviderConfig.SmallModel != "" {
				F.KeyValue("smallModel", cfg.ProviderConfig.SmallModel)
			}
			F.Println()

			// Git provider config
			F.Section("Git Provider")
			gitProvider := cfg.GitProvider
			if gitProvider == "" {
				F.KeyValue("provider", "(not configured)")
				F.Info("Run: reposwarm config git setup")
			} else {
				b, _ := config.GetGitProviderBundle(gitProvider)
				label := gitProvider
				if b != nil {
					label = fmt.Sprintf("%s (%s)", b.Label, gitProvider)
				}
				F.KeyValue("provider", label)
			}
			F.Println()

			// Show server-side config if API is reachable
			client, err := getClient()
			if err == nil {
				var serverCfg api.ConfigResponse
				if err := client.Get(ctx(), "/config", &serverCfg); err == nil {
					F.Section("Server Configuration")
					F.KeyValue("defaultModel", serverCfg.DefaultModel)
					F.KeyValue("chunkSize", fmt.Sprint(serverCfg.ChunkSize))
					F.KeyValue("parallelLimit", fmt.Sprint(serverCfg.ParallelLimit))

					// Config drift warning — skip if models are aliases of the same thing
					if cfg.EffectiveModel() != serverCfg.DefaultModel && serverCfg.DefaultModel != "" {
						// Check if one model ID is a versioned form of the other
						// e.g. "claude-sonnet-5-5" vs "us.anthropic.claude-sonnet-5-5"
						cliModel := cfg.EffectiveModel()
						srvModel := serverCfg.DefaultModel
						sameFamily := false
						for _, a := range config.KnownAliases() {
							if (cliModel == a.Bedrock || cliModel == a.Anthropic) &&
								(srvModel == a.Bedrock || srvModel == a.Anthropic) {
								sameFamily = true
								break
							}
						}
						// Also check substring match (e.g. both contain "claude-sonnet-4")
						if !sameFamily {
							// Extract the model family name (strip version suffixes)
							cliBase := strings.Split(strings.TrimPrefix(cliModel, "us."), "-v")[0]
							srvBase := strings.Split(strings.TrimPrefix(srvModel, "us."), "-v")[0]
							if strings.HasPrefix(cliBase, srvBase) || strings.HasPrefix(srvBase, cliBase) {
								sameFamily = true
							}
						}
						if !sameFamily {
							F.Println()
							F.Warning(fmt.Sprintf("Model drift: CLI default '%s' ≠ server '%s'", cliModel, srvModel))
						}
					}
					F.Println()
				}
			}

			return nil
		},
	}
}

func newConfigSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a configuration value",
		Args:  friendlyExactArgs(2, "reposwarm config set <key> <value>\n\nExample:\n  reposwarm config set apiUrl http://localhost:3000"),
		RunE: func(cmd *cobra.Command, args []string) error {
			// The file as it is on disk: REPOSWARM_API_URL and
			// REPOSWARM_API_TOKEN are for one run and must not be saved.
			cfg, err := config.LoadFile()
			if err != nil {
				return err
			}

			oldProxyURL := cfg.ProviderConfig.ProxyURL
			if err := config.Set(cfg, args[0], args[1]); err != nil {
				return err
			}

			if err := config.Save(cfg); err != nil {
				return err
			}

			shown := args[1]
			if args[0] == "apiUrl" || args[0] == "proxyUrl" {
				shown = config.RedactURL(shown) // the URL may hold a password
			}
			output.F.Success(fmt.Sprintf("Set %s = %s", args[0], shown))
			if args[0] == "proxyUrl" && args[1] != "" && !sameAddress(args[1], oldProxyURL) && cfg.ProviderConfig.ProxyKey != "" {
				say("warning", "The saved proxy key stays and can be sent to this URL. If it is another proxy's key, set the new one: reposwarm config set proxyKey <key>")
			}
			if args[0] == "bindAddress" || args[0] == "mountAwsDir" {
				if !config.BindAddressIsLocalOnly(cfg.EffectiveBindAddress()) {
					output.F.Warning(config.OpenBindWarning(cfg.EffectiveBindAddress()))
				}
				output.F.Info("Apply it to a local install: reposwarm upgrade all")
			}
			return nil
		},
	}
}
