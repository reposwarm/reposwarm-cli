package commands

import (
	"fmt"
	"strings"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newConfigModelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model",
		Short: "Configure investigation model",
	}
	cmd.AddCommand(newModelSetCmd())
	cmd.AddCommand(newModelShowCmd())
	cmd.AddCommand(newModelListCmd())
	cmd.AddCommand(newModelPinCmd())
	return cmd
}

func newModelSetCmd() *cobra.Command {
	var syncWorker bool

	cmd := &cobra.Command{
		Use:   "set <alias|model-id>",
		Short: "Set the default investigation model",
		Long: `Set the model used for investigations. Accepts aliases or full model IDs.

Aliases: sonnet (default), opus, haiku, fable, sonnet-4.6, opus-4.6
These resolve to the correct model ID based on your configured provider.

Examples:
  reposwarm config model set opus
  reposwarm config model set claude-opus-5-5
  reposwarm config model set sonnet --sync`,
		Args: friendlyExactArgs(1, "reposwarm config model set <alias|model-id>\n\nAliases: sonnet, opus, haiku, fable, sonnet-4.6, opus-4.6\n\nExample:\n  reposwarm config model set opus"),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadFile() // saved below: no env overrides
			if err != nil {
				return err
			}

			provider := cfg.EffectiveProvider()
			input, err := config.NormalizeModelInput(args[0], provider)
			if err != nil {
				return fmt.Errorf("%w (aliases: %s; to stop sending a model and use the worker's own: reposwarm config set defaultModel \"\")", err, aliasList())
			}
			resolved := config.ResolveModel(input, provider, cfg.ProviderConfig.ModelPins)
			if reason := config.RetiredModelReason(resolved); reason != "" {
				return fmt.Errorf("model %s (aliases: %s; a stale pin is fixed by 'reposwarm config model pin')", reason, aliasList())
			}
			cfg.DefaultModel, cfg.ModelChosen = resolved, true

			if err := config.Save(cfg); err != nil {
				return err
			}

			// Sync to worker env
			if syncWorker {
				if err := syncWorkerModel(cfg, resolved); err != nil {
					return fmt.Errorf("worker env not updated: %w (local config was saved with model %s; retry: reposwarm config model set %s --sync)", err, resolved, input)
				}
			}

			if flagJSON {
				return output.JSON(map[string]any{
					"input":    input,
					"resolved": resolved,
					"provider": string(provider),
					"synced":   syncWorker,
				})
			}

			if input != resolved {
				output.Successf("Model set: %s → %s (provider: %s)", input, resolved, provider)
			} else {
				output.Successf("Model set: %s (provider: %s)", resolved, provider)
			}
			if syncWorker {
				output.F.Info("Worker env synced. Restart to apply: reposwarm restart worker")
			} else {
				output.F.Info(fmt.Sprintf("To sync to worker: reposwarm config model set %s --sync", input))
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&syncWorker, "sync", false, "Also update worker env var")
	return cmd
}

// syncWorkerModel sets ANTHROPIC_MODEL in the worker env: in worker.env with
// Docker, otherwise through the API.
func syncWorkerModel(cfg *config.Config, model string) error {
	envPath := dockerWorkerEnvPath(cfg)
	if envPath != "" {
		if err := writeModelLines(cfg, envPath, map[string]string{"ANTHROPIC_MODEL": model}); err != nil {
			return err
		}
	}
	client, err := getClient()
	if err == nil {
		err = putWorkerVar(client, "ANTHROPIC_MODEL", model)
	}
	if envPath != "" {
		return nil // the API's copy is only shown
	}
	return err
}

// pinDockerWorker writes the pins, and the model when the user chose one, to
// worker.env. Keys and other settings are for the provider commands.
func pinDockerWorker(cfg *config.Config, envPath string) error {
	vars := config.WorkerEnvVars(&cfg.ProviderConfig, cfg.ChosenModel())
	for name, value := range vars {
		_, isPin := pinLineAlias(name)
		if !isPin && (name != "ANTHROPIC_MODEL" || value == "") {
			delete(vars, name)
		}
	}
	before, model := unquoted(readEnvLines(envPath)["ANTHROPIC_MODEL"]), vars["ANTHROPIC_MODEL"]
	if err := writeModelLines(cfg, envPath, vars); err != nil {
		return err
	}
	if before != "" && model != "" && before != model {
		say("note", fmt.Sprintf("The worker's model was %s and is now %s, the one you chose", before, model))
	}
	return nil
}

// writeModelLines writes model names to worker.env, unless the worker still runs
// another provider, which can name its models in another way: 'config set
// provider' does not change the worker.
func writeModelLines(cfg *config.Config, envPath string, vars map[string]string) error {
	settings, err := workerSettings(cfg)
	if err != nil {
		return err
	}
	provider, inFile := cfg.EffectiveProvider(), providerOfWorker(settings, &cfg.ProviderConfig)
	hasProvider := inFile != string(config.ProviderAnthropic) || settings["ANTHROPIC_API_KEY"] != ""
	if hasProvider && inFile != string(provider) {
		return fmt.Errorf("the worker still runs %s; this gives it %s and the model: reposwarm config provider set %s", inFile, provider, provider)
	}
	return writeWorkerEnv(envPath, vars)
}

func newModelShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show configured model across CLI, server, and worker",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			provider := cfg.EffectiveProvider()
			cliModel := cfg.ModelLabel() // "worker's own model" when none is sent

			// Get server model
			var serverModel string
			client, clientErr := getClient()
			if clientErr == nil {
				var serverCfg struct {
					DefaultModel string `json:"defaultModel"`
				}
				if err := client.Get(ctx(), "/config", &serverCfg); err == nil {
					serverModel = serverCfg.DefaultModel
				}
			}

			// Get worker model from env
			var workerModel string
			if env, err := workerSettings(cfg); err == nil {
				workerModel = env["ANTHROPIC_MODEL"]
			}

			if flagJSON {
				return output.JSON(map[string]any{
					"provider":    string(provider),
					"cliModel":    cliModel,
					"serverModel": serverModel,
					"workerModel": workerModel,
					"pins":        cfg.ProviderConfig.ModelPins,
					"smallModel":  cfg.ProviderConfig.SmallModel,
				})
			}

			F := output.F
			F.Section("Model Configuration")
			F.KeyValue("Provider", string(provider))
			F.KeyValue("CLI Model", cliModel)

			if serverModel != "" {
				F.KeyValue("Server Model", serverModel)
			} else {
				F.KeyValue("Server Model", output.Dim("(unavailable)"))
			}

			if workerModel != "" {
				F.KeyValue("Worker Model", workerModel)
			} else {
				F.KeyValue("Worker Model", output.Dim("(unavailable)"))
			}

			// Drift detection (only when the CLI sends a model)
			chosen := cfg.ChosenModel() != ""
			if chosen && serverModel != "" && serverModel != cliModel {
				F.Println()
				F.Warning(fmt.Sprintf("⚠ CLI (%s) ≠ Server (%s)", cliModel, serverModel))
			}
			if chosen && workerModel != "" && workerModel != cliModel {
				F.Println()
				F.Warning(fmt.Sprintf("⚠ CLI (%s) ≠ Worker (%s)", cliModel, workerModel))
				F.Info(fmt.Sprintf("Sync: reposwarm config model set %s --sync", reverseResolve(cliModel, provider)))
			}

			if len(cfg.ProviderConfig.ModelPins) > 0 {
				F.Println()
				F.Section("Pinned Versions")
				for alias, id := range cfg.ProviderConfig.ModelPins {
					F.KeyValue(alias, id)
				}
			}

			return nil
		},
	}
	return cmd
}

func newModelListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List available model aliases and their resolved IDs",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			provider := cfg.EffectiveProvider()
			aliases := config.KnownAliases()

			if flagJSON {
				var models []map[string]string
				for _, a := range aliases {
					resolved := config.ResolveModel(a.Alias, provider, cfg.ProviderConfig.ModelPins)
					m := map[string]string{
						"alias":     a.Alias,
						"resolved":  resolved,
						"anthropic": a.Anthropic,
						"bedrock":   a.Bedrock,
					}
					if pin, ok := cfg.ProviderConfig.ModelPins[a.Alias]; ok {
						m["pinned"] = pin
					}
					models = append(models, m)
				}
				return output.JSON(map[string]any{
					"provider": string(provider),
					"models":   models,
				})
			}

			F := output.F
			F.Section(fmt.Sprintf("Available Models (provider: %s)", provider))
			F.Println()

			headers := []string{"Alias", "Resolved ID", "Pinned?"}
			var rows [][]string
			for _, a := range aliases {
				resolved := config.ResolveModel(a.Alias, provider, cfg.ProviderConfig.ModelPins)
				pinned := "—"
				if pin, ok := cfg.ProviderConfig.ModelPins[a.Alias]; ok {
					pinned = output.Green("✓ " + pin)
					if pin != resolved {
						pinned = output.Yellow("✓ " + pin + " (overrides)")
					}
				}

				current := ""
				if resolved == cfg.EffectiveModel() {
					current = " " + output.Green("← current")
				}

				rows = append(rows, []string{a.Alias, resolved + current, pinned})
			}

			output.Table(headers, rows)
			fmt.Println()
			F.Info("Set model: reposwarm config model set <alias>")
			F.Info("Pin all:   reposwarm config model pin")
			return nil
		},
	}
	return cmd
}

func newModelPinCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pin",
		Short: "Pin all model aliases to current versions (prevents version drift)",
		Long: `Pin model aliases to specific version IDs.

Without pinning, aliases like "sonnet" resolve to the latest version.
When Anthropic releases new versions, your investigations may silently
change behavior. Pinning locks each alias to a specific version.

This is especially important for Bedrock, where model IDs include
version suffixes.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadFile() // saved below: no env overrides
			if err != nil {
				return err
			}

			provider := cfg.EffectiveProvider()
			cfg.ProviderConfig.ModelPins = map[string]string{}

			for _, a := range config.KnownAliases() {
				switch provider {
				case config.ProviderBedrock:
					cfg.ProviderConfig.ModelPins[a.Alias] = a.Bedrock
				default:
					cfg.ProviderConfig.ModelPins[a.Alias] = a.Anthropic
				}
			}

			if err := config.Save(cfg); err != nil {
				return err
			}

			// Sync pins to worker
			envPath := dockerWorkerEnvPath(cfg)
			if envPath != "" {
				if err := pinDockerWorker(cfg, envPath); err != nil {
					return fmt.Errorf("worker env not updated: %w (the pins were saved in the local config; retry: reposwarm config model pin)", err)
				}
			}
			client, clientErr := getClient()
			if clientErr == nil {
				workerVars := config.WorkerEnvVars(&cfg.ProviderConfig, cfg.DefaultModel)
				if env, err := workerEnvBehindAPI(client); err != nil || env["AWS_PROFILE"] != "" {
					delete(workerVars, "AWS_PROFILE") // the worker's own can be another one
				}
				for k, v := range workerVars {
					body := map[string]string{"value": v}
					var resp any
					client.Put(ctx(), "/workers/worker-1/env/"+api.PathSegment(k), body, &resp)
				}
			}

			if flagJSON {
				return output.JSON(map[string]any{
					"provider": string(provider),
					"pins":     cfg.ProviderConfig.ModelPins,
				})
			}

			output.Successf("All model aliases pinned for %s:", provider)
			for alias, id := range cfg.ProviderConfig.ModelPins {
				output.F.KeyValue(alias, id)
			}
			if clientErr == nil || envPath != "" {
				fmt.Println()
				output.F.Warning("Restart worker to apply: reposwarm restart worker")
			}
			return nil
		},
	}
	return cmd
}

// reverseResolve attempts to find the alias for a model ID.
func reverseResolve(modelID string, provider config.Provider) string {
	for _, a := range config.KnownAliases() {
		switch provider {
		case config.ProviderBedrock:
			if a.Bedrock == modelID {
				return a.Alias
			}
		default:
			if a.Anthropic == modelID {
				return a.Alias
			}
		}
	}
	return modelID
}

// isAlias returns true if the input is a known model alias.
func isAlias(input string) bool {
	for _, a := range config.KnownAliases() {
		if a.Alias == input {
			return true
		}
	}
	return false
}

func formatProviderList() string {
	return strings.Join(config.ValidProviders(), ", ")
}
