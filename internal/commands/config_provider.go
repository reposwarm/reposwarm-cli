package commands

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
	"github.com/spf13/cobra"
)

func newConfigProviderCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "provider",
		Short: "Configure LLM provider (Anthropic, Bedrock, LiteLLM)",
	}
	cmd.AddCommand(newProviderSetupCmd())
	cmd.AddCommand(newProviderSetCmd())
	cmd.AddCommand(newProviderShowCmd())
	return cmd
}

func newProviderSetupCmd() *cobra.Command {
	var (
		providerFlag   string
		regionFlag     string
		modelFlag      string
		proxyURLFlag   string
		proxyKeyFlag   string
		pinFlag        bool
		nonInterFlag   bool
		authMethodFlag string
		awsProfileFlag string
		awsKeyFlag        string
		awsSecretFlag     string
		bedrockAPIKeyFlag string
		apiKeyFlag        string
	)

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Interactive provider setup wizard",
		Long: `Set up the LLM provider for RepoSwarm investigations.

Supported providers:
  anthropic  — Direct Anthropic API (needs ANTHROPIC_API_KEY)
  bedrock    — Amazon Bedrock (needs AWS credentials)
  litellm    — LiteLLM proxy (needs proxy URL and optional key)

Interactive mode walks you through each step. It needs a terminal. Enter keeps
what is saved, Ctrl-D stops and changes nothing.
Non-interactive mode requires --provider and provider-specific flags.

Run it again and what you do not give stays as it is saved: key, proxy URL,
region, auth method, model and pins (--pin=false drops the pins). A proxy key
stays with its URL: with another --proxy-url give --proxy-key too.

Examples:
  reposwarm config provider setup
  reposwarm config provider setup --provider bedrock --region us-east-1 --model opus --pin
  reposwarm config provider setup --provider litellm --proxy-url https://my-proxy.example.com --model sonnet`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadFile() // saved below: no env overrides
			if err != nil {
				return err
			}

			// The saved proxy key, or a key next to a gateway's URL, is no Anthropic key
			shellKey := os.Getenv("ANTHROPIC_API_KEY")
			if shellKey == cfg.ProviderConfig.ProxyKey || config.IsGateway(os.Getenv("ANTHROPIC_BASE_URL")) {
				shellKey = ""
			}

			provider := providerFlag
			region := regionFlag
			model := modelFlag
			proxyURL := proxyURLFlag
			proxyKey := proxyKeyFlag
			pin := pinFlag
			pinGiven := cmd.Flags().Changed("pin")
			authMethod := authMethodFlag
			if authMethod != "" {
				// Check the name before any prompt, send or save, and use the
				// stored name ("api-key" is "api-keys") from here on.
				parsed, err := config.ParseBedrockAuth(authMethod)
				if err != nil {
					return err
				}
				authMethod = string(parsed)
			}
			authNamed := authMethod != "" // Enter at the prompt names none
			savedProvider := cfg.ProviderConfig
			awsProfile := awsProfileFlag
			awsKey := awsKeyFlag
			awsSecret := awsSecretFlag
			bedrockAPIKey := bedrockAPIKeyFlag
			apiKey := apiKeyFlag
			keys := keySetup{saved: savedProvider, shellKey: shellKey}

			if !nonInterFlag && !flagAgent && provider == "" {
				// Interactive mode. With nobody to answer, the prompts' defaults
				// would replace the saved provider.
				if !stdinIsTerminal() {
					return fmt.Errorf("--provider is required when stdin is not a terminal, for example: reposwarm config provider setup --provider anthropic --api-key <key>")
				}
				in := &answers{reader: bufio.NewReader(os.Stdin)}

				fmt.Println()
				output.F.Section("Provider Setup")
				fmt.Println()
				fmt.Println("  Which LLM provider should RepoSwarm use?")
				fmt.Println()
				fmt.Println("  1) anthropic  — Direct Anthropic API (API key)")
				fmt.Println("  2) bedrock    — Amazon Bedrock (AWS credentials)")
				fmt.Println("  3) litellm    — LiteLLM proxy (custom endpoint)")
				fmt.Println()

				question, fallback := "Provider [1/2/3]", "anthropic"
				if saved := string(savedProvider.Provider); config.IsValidProvider(saved) {
					question, fallback = question+" (Enter keeps "+saved+")", saved
				}
				provider = promptChoice(in, question, map[string]string{
					"1": "anthropic", "2": "bedrock", "3": "litellm",
					"anthropic": "anthropic", "bedrock": "bedrock", "litellm": "litellm",
				}, fallback)
				if in.ended {
					return errInputEnded
				}

				switch config.Provider(provider) {
				case config.ProviderBedrock:
					if region == "" {
						// Enter keeps the saved region, see below
						region = promptString(in, "AWS Region ["+orDefault(cfg.ProviderConfig.AWSRegion, "us-east-1")+"]", "")
					}

					// Ask for auth method. Enter keeps the saved one, with its
					// credentials, and so asks for none.
					if authMethod == "" {
						keeps := "Enter changes no credential"
						if savedProvider.BedrockAuth != "" {
							keeps = "Enter keeps " + string(savedProvider.BedrockAuth)
						}
						fmt.Println()
						fmt.Println("  How does the worker authenticate with AWS?")
						fmt.Println()
						fmt.Println("  1) iam-role     — EC2 instance profile or ECS task role (recommended)")
						fmt.Println("  2) access-keys  — AWS access key + secret key")
						fmt.Println("  3) profile      — Named AWS profile (~/.aws/credentials or SSO)")
						fmt.Println("  4) api-keys     — Bedrock API keys (from AWS console)")
						fmt.Println()

						authMethod = promptChoice(in, "Auth method [1/2/3/4] ("+keeps+")", map[string]string{
							"1": "iam-role", "2": "access-keys", "3": "profile", "4": "api-keys",
							"iam-role": "iam-role", "access-keys": "access-keys", "profile": "profile", "api-keys": "api-keys",
							"long-term-keys": "access-keys", // legacy alias
						}, "")
						authNamed = authMethod != ""
					}

					// Prompt for auth-specific info
					switch config.BedrockAuthMethod(authMethod) {
					case config.BedrockAuthLongTermKeys, config.BedrockAuthAccessKeys:
						if awsKey == "" {
							awsKey = promptString(in, "AWS Access Key ID", "")
						}
						if awsSecret == "" {
							awsSecret = promptString(in, "AWS Secret Access Key", "")
						}
					case config.BedrockAuthAPIKeys:
						if bedrockAPIKey == "" {
							bedrockAPIKey = promptString(in, "Bedrock API Key", "")
						}
					case config.BedrockAuthProfile, config.BedrockAuthSSO:
						if awsProfile == "" {
							fallback := orDefault(savedProvider.AWSProfile, "default")
							awsProfile = promptString(in, "AWS Profile name ["+fallback+"]", "")
							if awsProfile == "" {
								cfg.ProviderConfig.AWSProfile = fallback
							}
						}
					}

				case config.ProviderAnthropic:
					if saved := keys.savedAnthropicKey(); apiKey == "" && saved != "" {
						apiKey = promptString(in, "Anthropic API Key ["+config.MaskedToken(saved)+", Enter keeps it]", "")
					} else if apiKey == "" && shellKey == "" {
						apiKey = promptString(in, "Anthropic API Key", "")
					}

				case config.ProviderLiteLLM:
					if saved := savedProvider.ProxyURL; proxyURL == "" && saved != "" {
						// Enter keeps the saved URL, see below
						proxyURL = promptString(in, "LiteLLM proxy URL ["+config.RedactURL(saved)+"]", "")
					} else if proxyURL == "" {
						proxyURL = promptString(in, "LiteLLM proxy URL", "http://localhost:4000")
					}
					if proxyKey == "" {
						question := "LiteLLM proxy API key (blank if none)"
						if savedProvider.ProxyKey != "" && (proxyURL == "" || proxyURL == savedProvider.ProxyURL) {
							question = "LiteLLM proxy API key [" + config.MaskedToken(savedProvider.ProxyKey) + ", Enter keeps it]"
						}
						proxyKey = promptString(in, question, "")
					}
				}

				if model == "" {
					fmt.Println()
					fmt.Println("  Model aliases: " + aliasList())
					fmt.Println("  Or specify a full model ID.")
					if kept := keptModel(cfg, config.Provider(provider)); kept != "" {
						model = promptString(in, "Model ["+kept+"]", "") // Enter keeps it, see below
					} else {
						model = promptString(in, "Model", "sonnet")
					}
				}

				if !pin {
					fmt.Println()
					question := "Pin model versions? (recommended for stability) [y/N]"
					if len(savedProvider.ModelPins) > 0 && config.Provider(provider) == cfg.EffectiveProvider() {
						question = "Pin model versions again? n drops the saved pins [y/n, Enter keeps them]"
					}
					pinStr := strings.ToLower(promptString(in, question, ""))
					pin = pinStr == "y" || pinStr == "yes"
					pinGiven = pinGiven || pinStr != ""
				}
				if in.ended {
					return errInputEnded
				}
			}

			if provider == "" {
				return fmt.Errorf("--provider is required in non-interactive mode")
			}
			if !config.IsValidProvider(provider) {
				return fmt.Errorf("unknown provider: %s (valid: %s)", provider, strings.Join(config.ValidProviders(), ", "))
			}

			// Apply to config
			oldProvider := cfg.EffectiveProvider()
			authChange := credentialChange{saved: savedProvider.BedrockAuth, savedProfile: savedProvider.AWSProfile, needsAWS: cfg.GitProvider == "codecommit", given: map[string]string{}}
			if authNamed {
				authChange.chosen = config.BedrockAuthMethod(authMethod)
			}
			kept := keptModel(cfg, config.Provider(provider))
			if config.Provider(provider) != oldProvider {
				cfg.ProviderConfig.SmallModel = config.ModelForProvider(cfg.ProviderConfig.SmallModel, oldProvider, config.Provider(provider), nil)
			}
			cfg.ProviderConfig.Provider = config.Provider(provider)
			regionNamed := region != "" // by flag or typed at the prompt

			switch config.Provider(provider) {
			case config.ProviderBedrock:
				if region == "" {
					region = orDefault(cfg.ProviderConfig.AWSRegion, "us-east-1")
				}
				cfg.ProviderConfig.AWSRegion = region

				// Set auth method
				if authMethod == "" {
					authMethod = orDefault(string(savedProvider.BedrockAuth), "iam-role")
				}
				cfg.ProviderConfig.BedrockAuth = config.BedrockAuthMethod(authMethod)

				// Set profile if using profile auth
				if awsProfile != "" && (config.BedrockAuthMethod(authMethod) == config.BedrockAuthProfile ||
					config.BedrockAuthMethod(authMethod) == config.BedrockAuthSSO) {
					authChange.given["AWS_PROFILE"] = awsProfile
					cfg.ProviderConfig.AWSProfile = awsProfile
				}
			}

			keys.provider, keys.sameAsOld = config.Provider(provider), config.Provider(provider) == oldProvider
			keys.keyGiven = apiKey != ""
			if keys.provider == config.ProviderLiteLLM {
				keys.keyGiven = proxyKey != "" || cmd.Flags().Changed("proxy-key") // "" says that there is none
			}
			keys.urlGiven = proxyURL != ""
			if err := keys.apply(&cfg.ProviderConfig, apiKey, proxyURL, proxyKey); err != nil {
				return err
			}
			if keys.provider == config.ProviderLiteLLM {
				proxyURL = cfg.ProviderConfig.ProxyURL
			}

			// Pins hold the old provider's model IDs: a switch drops them
			if config.Provider(provider) != oldProvider || pinGiven {
				cfg.ProviderConfig.ModelPins = nil
			}
			pins := cfg.ProviderConfig.ModelPins
			droppedPins, droppedNames := dropUnfitPins(pins, config.Provider(provider))
			if pinGiven && !pin {
				droppedPins = savedProvider.ModelPins
			}

			// Resolve model. A model given by flag or at the prompt is the
			// user's choice and is sent with each run, and stays until another
			// is given; the "sonnet" fallback is not (see Config.ChosenModel).
			modelChosen := model != "" || kept != ""
			if model != "" {
				var err error
				if model, err = config.NormalizeModelInput(model, config.Provider(provider)); err != nil {
					return fmt.Errorf("%w (aliases: %s)", err, aliasList())
				}
			} else {
				model = orDefault(kept, "sonnet")
			}
			resolved := config.ResolveModel(model, config.Provider(provider), pins)
			if reason := config.RetiredModelReason(resolved); reason != "" {
				return fmt.Errorf("model %s (aliases: %s)", reason, aliasList())
			}
			if old := cfg.ChosenModel(); old != "" && !modelChosen {
				say("note", fmt.Sprintf("The saved model %s does not look like one of %s, so the model is now %s", old, provider, resolved))
			}
			cfg.DefaultModel, cfg.ModelChosen = resolved, modelChosen

			if pin {
				cfg.ProviderConfig.ModelPins = map[string]string{}
				for _, a := range config.KnownAliases() {
					switch config.Provider(provider) {
					case config.ProviderBedrock:
						cfg.ProviderConfig.ModelPins[a.Alias] = a.Bedrock
					default:
						cfg.ProviderConfig.ModelPins[a.Alias] = a.Anthropic
					}
				}
			}

			// Push env vars to worker via API (before saving config, for inference check)
			workerVars := config.WorkerEnvVars(&cfg.ProviderConfig, model)

			// Add AWS credentials for access-keys auth
			if config.Provider(provider) == config.ProviderBedrock &&
			   (config.BedrockAuthMethod(authMethod) == config.BedrockAuthLongTermKeys ||
			    config.BedrockAuthMethod(authMethod) == config.BedrockAuthAccessKeys) {
				if awsKey != "" {
					workerVars["AWS_ACCESS_KEY_ID"], authChange.given["AWS_ACCESS_KEY_ID"] = awsKey, awsKey
				}
				if awsSecret != "" {
					workerVars["AWS_SECRET_ACCESS_KEY"], authChange.given["AWS_SECRET_ACCESS_KEY"] = awsSecret, awsSecret
				}
			}
			// Add Bedrock API key for api-keys auth
			if config.Provider(provider) == config.ProviderBedrock &&
			   config.BedrockAuthMethod(authMethod) == config.BedrockAuthAPIKeys {
				if bedrockAPIKey != "" {
					workerVars["AWS_BEARER_TOKEN_BEDROCK"], authChange.given["AWS_BEARER_TOKEN_BEDROCK"] = bedrockAPIKey, bedrockAPIKey
				}
			}

			client, clientErr := getClient()
			inferenceOK := false
			workerRestarted := false
			var syncErrs []string // worker env values that were not written

			cfgLocal, cfgErr := config.Load()
			dockerDir := "" // stays empty without Docker
			if cfgErr == nil && isLocalInstall(cfgLocal) {
				dockerDir = getComposeDir(cfgLocal)
			}
			keys.composeDir = dockerDir
			isBedrock := config.Provider(provider) == config.ProviderBedrock
			if isBedrock {
				authChange.readBefore(dockerDir, client, clientErr)
				authChange.keepProfile(&cfg.ProviderConfig, workerVars)
			}
			if clientErr != nil {
				client = nil
			}
			if err := keys.fitWorker(&cfg.ProviderConfig, workerVars, client); err != nil {
				return err
			}
			if !pin {
				leavePinLines(workerVars, dockerDir)
			}
			keys.say(cfg.ProviderConfig)
			// dropOldAuth runs once the new values are written
			var oldCredentials []string // could not be removed
			dropOldAuth := func(writeErr error) {
				if !isBedrock {
					return
				}
				oldCredentials = authChange.finish(cfg.ProviderConfig.BedrockAuth, writeErr)
				for _, key := range oldCredentials {
					syncErrs = append(syncErrs, fmt.Sprintf("%s: the old value was not removed; after a retry, run: %s", key, unsetCommand(key)))
				}
			}

			// For Docker Compose installs, write worker env to worker.env file
			if cfgErr == nil && isLocalInstall(cfgLocal) {
				composeDir := getComposeDir(cfgLocal)
				if composeDir != "" {
					if config.Provider(provider) == config.ProviderBedrock {
						if regionNamed {
							writeComposeVar(composeDir, "AWS_REGION", region)
						} else {
							sayOtherRegion(composeDir, region)
						}
					}
					workerEnvPath := filepath.Join(composeDir, "worker.env")
					err := writeWorkerEnvForProvider(workerEnvPath, workerVars, provider, string(oldProvider), droppedPins)
					if err != nil {
						syncErrs = append(syncErrs, fmt.Sprintf("%s: %v", workerEnvPath, err))
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Could not write worker.env: %v", err))
						}
					} else if !flagJSON {
						output.F.Success(fmt.Sprintf("Worker env vars written to %s", workerEnvPath))
					}
					dropOldAuth(err)

					// Auto-restart worker to pick up new env
					// Stop first to avoid Docker rename collision, then recreate
					stopCmd := exec.Command("docker", "compose", "stop", "worker")
					stopCmd.Dir = composeDir
					_, _ = stopCmd.CombinedOutput()

					restartCmd := exec.Command("docker", "compose", "up", "-d", "--force-recreate", "worker")
					restartCmd.Dir = composeDir
					if restartOut, err := restartCmd.CombinedOutput(); err != nil {
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Could not restart worker: %v\n%s", err, string(restartOut)))
						}
					} else {
						workerRestarted = true
						if !flagJSON {
							output.F.Success("Worker restarted")
							output.F.Info("Waiting for worker to be healthy...")
						}
						if err := bootstrap.WaitForDockerHealth(cfg.EffectiveInstallDir(), "worker", 60); err != nil {
							if !flagJSON {
								output.F.Warning(fmt.Sprintf("Worker health check timed out: %v", err))
							}
						} else if !flagJSON {
							output.F.Success("Worker is healthy")
						}
					}
				}
			}

			if clientErr == nil {
				// For non-Docker installs, also sync env vars via API
				cfg2, cfgErr2 := config.Load()
				isDocker := cfgErr2 == nil && isLocalInstall(cfg2) && getComposeDir(cfg2) != ""
				var writeErr error
				if !isDocker {
					for k, err := range keys.sendWorkerVars(client, workerVars) {
						writeErr = err
						syncErrs = append(syncErrs, fmt.Sprintf("%s: %v", k, err))
						if !flagJSON {
							output.F.Warning(fmt.Sprintf("Could not set worker env %s: %v", k, err))
						}
					}
					dropOldAuth(writeErr)
				}
				if !isDocker {
					sayWhatASwitchLeaves(client, string(oldProvider), provider, workerVars, writeErr, keys.told)
				}

				// Run inference health check after worker has restarted
				// Skip for Docker installs — API container can't test worker inference
				// Use 'reposwarm preflight' instead for Docker setups
				dockerCfg, _ := config.Load()
				isDockerSetup := isLocalInstall(dockerCfg) && getComposeDir(dockerCfg) != ""

				if isDockerSetup {
					if !flagJSON {
						fmt.Println()
						output.F.Info("Inference check skipped (Docker install — use 'reposwarm preflight' to verify)")
					}
				} else if keys.unchecked {
					say("note", noInferenceCheck)
				} else {
				// Give the worker a moment to fully initialize with new env
				time.Sleep(settleTime)

				if !flagJSON {
					fmt.Println()
					output.F.Section("Inference Health Check")
					fmt.Print("  Testing model connection... ")
				}

				var inferenceResp struct {
					Success     bool   `json:"success"`
					Provider    string `json:"provider"`
					Model       string `json:"model"`
					AuthMethod  string `json:"authMethod"`
					LatencyMs   int    `json:"latencyMs"`
					Response    string `json:"response"`
					Error       string `json:"error"`
					Hint        string `json:"hint"`
				}

				if err := client.Post(ctx(), "/workers/worker-1/inference-check", nil, &inferenceResp); err != nil {
					if !flagJSON {
						output.F.Println()
						output.F.Warning(fmt.Sprintf("Could not run inference check: %v", err))
						output.F.Info("The inference-check endpoint may not be available on this API server version.")
						output.F.Info("Saving config anyway — verify manually with: reposwarm doctor")
					}
				} else if inferenceResp.Success {
					inferenceOK = true
					if !flagJSON {
						output.Successf("✓ inference working (%dms)", inferenceResp.LatencyMs)
					}
				} else {
					if !flagJSON {
						output.F.Println()
						output.F.Error(fmt.Sprintf("✗ inference FAILED: %s", inferenceResp.Error))
						if inferenceResp.Hint != "" {
							output.F.Info(fmt.Sprintf("Hint: %s", inferenceResp.Hint))
						}
						fmt.Println()
						output.F.Warning("⚠ The model could not be reached with these settings.")
						output.F.Info("Possible fixes:")
						switch config.BedrockAuthMethod(authMethod) {
						case config.BedrockAuthIAMRole:
							output.F.Info("  • Check IAM role has bedrock:InvokeModel permission")
							output.F.Info("  • Verify the model is enabled in your AWS account/region")
							output.F.Info("  • Try: aws bedrock list-inference-profiles --region " + region)
						case config.BedrockAuthLongTermKeys, config.BedrockAuthAccessKeys:
							output.F.Info("  • Check AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are correct")
							output.F.Info("  • Verify the IAM user has bedrock:InvokeModel permission")
						case config.BedrockAuthAPIKeys:
							output.F.Info("  • Check AWS_BEARER_TOKEN_BEDROCK is a valid Bedrock API key")
							output.F.Info("  • Get one from: AWS Console → Bedrock → API keys")
						case config.BedrockAuthSSO, config.BedrockAuthProfile:
							output.F.Info("  • Run: aws sso login --profile=" + cfg.ProviderConfig.AWSProfile)
							output.F.Info("  • Check profile has bedrock:InvokeModel permission")
						}
						if config.Provider(provider) == config.ProviderAnthropic {
							output.F.Info("  • Check ANTHROPIC_API_KEY is valid")
							output.F.Info("  • Verify API key has access to the model")
						}
						output.F.Info("Saving config anyway — fix the issue and run: reposwarm doctor")
					}
				}
			} // end else (non-Docker inference check)
			} else if dockerDir == "" {
				dropOldAuth(clientErr)
			}

			// Save config (even if inference failed — user can fix later)
			if err := config.Save(cfg); err != nil {
				return fmt.Errorf("saving config: %w", err)
			}

			if clientErr != nil && !(cfgErr == nil && isLocalInstall(cfgLocal) && getComposeDir(cfgLocal) != "") {
				sayWhatASwitchLeaves(nil, string(oldProvider), provider, workerVars, clientErr, false)
			}

			syncErr := error(nil)
			if len(syncErrs) > 0 {
				sort.Strings(syncErrs)
				syncErr = fmt.Errorf("worker env not updated (%d failed: %s); local config was saved but the worker was not fully updated. Retry: %s",
					len(syncErrs), strings.Join(syncErrs, "; "), setupRetryCommand(cmd))
			}

			if flagJSON {
				if syncErr != nil {
					return syncErr
				}
				return output.JSON(map[string]any{
					"provider":       provider,
					"model":          resolved,
					"region":         region,
					"proxyUrl":       config.RedactURL(proxyURL),
					"pinned":         len(cfg.ProviderConfig.ModelPins) > 0,
					"workerVars":     keys.printable(workerVars),
					"inferenceCheck": inferenceOK,
				})
			}

			fmt.Println()
			output.Successf("Provider configured: %s", provider)
			output.F.KeyValue("Model", resolved)
			if region != "" {
				output.F.KeyValue("Region", region)
			}
			if proxyURL != "" {
				output.F.KeyValue("Proxy URL", config.RedactURL(proxyURL))
			}
			if len(cfg.ProviderConfig.ModelPins) > 0 {
				output.F.KeyValue("Pinned", "yes")
			}
			fmt.Println()

			if len(droppedNames) > 0 {
				output.F.Warning(fmt.Sprintf("Dropped model pins %s cannot use: %s", provider, strings.Join(droppedNames, ", ")))
			}

			if syncErr != nil {
				return syncErr
			}
			if clientErr == nil {
				output.Successf("Worker env vars synced (%d vars)", len(workerVars))
				if !workerRestarted {
					output.F.Warning("Worker restart required: reposwarm restart worker")
				}
			} else {
				output.F.Warning("Could not sync to worker API — set env vars manually")
				fmt.Println()
				for k, v := range keys.printable(workerVars) {
					if k == "ANTHROPIC_BASE_URL" {
						v = config.RedactURL(v) // the proxy URL may hold a password
					}
					fmt.Printf("  %s=%s\n", k, v)
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&providerFlag, "provider", "", "Provider (anthropic|bedrock|litellm)")
	cmd.Flags().StringVar(&regionFlag, "region", "", "AWS region (Bedrock)")
	cmd.Flags().StringVar(&modelFlag, "model", "", "Model alias or ID")
	cmd.Flags().StringVar(&proxyURLFlag, "proxy-url", "", "LiteLLM proxy URL")
	cmd.Flags().StringVar(&proxyKeyFlag, "proxy-key", "", "LiteLLM proxy API key")
	cmd.Flags().BoolVar(&pinFlag, "pin", false, "Pin model versions")
	cmd.Flags().BoolVar(&nonInterFlag, "non-interactive", false, "Skip prompts")
	cmd.Flags().StringVar(&authMethodFlag, "auth-method", "", "Bedrock auth method (iam-role|access-keys|profile|sso|api-keys)")
	cmd.Flags().StringVar(&authMethodFlag, "auth", "", "Bedrock auth method (alias for --auth-method)")
	cmd.Flags().MarkHidden("auth")
	cmd.Flags().StringVar(&awsProfileFlag, "aws-profile", "", "AWS profile name (for profile auth)")
	cmd.Flags().StringVar(&awsKeyFlag, "aws-key", "", "AWS access key ID (for access-keys auth)")
	cmd.Flags().StringVar(&awsSecretFlag, "aws-secret", "", "AWS secret access key (for access-keys auth)")
	cmd.Flags().StringVar(&bedrockAPIKeyFlag, "bedrock-key", "", "Bedrock API key (for api-keys auth)")
	cmd.Flags().StringVar(&apiKeyFlag, "api-key", "", "Anthropic API key (for anthropic provider)")
	return cmd
}

const noInferenceCheck = "Inference check skipped: the worker may not have the right key for its URL"

// setupRetryCommand repeats 'config provider setup' with the flags the user
// passed. Secret values are replaced by a placeholder, never printed.
func setupRetryCommand(cmd *cobra.Command) string {
	secret := map[string]bool{"api-key": true, "proxy-key": true, "aws-key": true, "aws-secret": true, "bedrock-key": true, "api-token": true}
	parts := []string{"reposwarm config provider setup"}
	for _, name := range []string{"non-interactive", "provider", "region", "auth-method", "auth", "aws-profile", "model", "pin",
		"proxy-url", "proxy-key", "api-key", "aws-key", "aws-secret", "bedrock-key", "api-url", "api-token"} {
		f := cmd.Flag(name)
		if f == nil || !f.Changed {
			continue
		}
		v := f.Value.String()
		switch {
		case f.Value.Type() == "bool":
			if v == "true" {
				parts = append(parts, "--"+name)
			}
			continue
		case secret[name] && v != "":
			v = "<" + name + ">"
		case name == "api-url" || name == "proxy-url":
			hidden := config.RedactURL(v) != v // a password in the URL is a secret too
			v = config.RedactURL(v)
			if strings.ContainsAny(v, " \t'\"$`\\|&;<>()*?") {
				v = "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
			}
			if hidden {
				v = "<" + v + ">" // to fill in: as it is, it would be saved with the wrong password
			}
		case v == "" || strings.ContainsAny(v, " \t'\"$`\\|&;<>()*?"):
			v = "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
		}
		parts = append(parts, "--"+name+" "+v)
	}
	return strings.Join(parts, " ")
}

func newProviderSetCmd() *cobra.Command {
	var checkFlag bool
	var setRegion, setAuthMethod, setModel string
	var setArchHubURL, setArchHubRepo, setGitToken string
	var setPinFlag bool

	cmd := &cobra.Command{
		Use:   "set <provider>",
		Short: "Quick-switch provider (the old provider's keys leave the worker)",
		Long: `Switch to another LLM provider and update the worker's settings.

In a Docker install the worker holds the keys of one provider at a time. A
switch removes the others from worker.env and names them:
  - An Anthropic key, a LiteLLM key or URL and an AWS profile given to
    'config provider setup' are saved in the CLI config. They come back with
    'config provider set' when you switch back (the profile while the auth
    method is still profile or sso).
  - AWS access keys, a Bedrock API key and a key set with 'config worker-env
    set' are saved nowhere else. Set them again after you switch back:
    reposwarm config worker-env set <KEY> <value>`,
		Args:  friendlyExactArgs(1, "reposwarm config provider set <provider>\n\nProviders: anthropic, bedrock, litellm\n\nExample:\n  reposwarm config provider set bedrock --auth-method iam-role --region us-east-1"),
		RunE: func(cmd *cobra.Command, args []string) error {
			provider := args[0]
			if !config.IsValidProvider(provider) {
				return fmt.Errorf("unknown provider: %s (valid: %s)", provider, strings.Join(config.ValidProviders(), ", "))
			}

			cfg, err := config.LoadFile() // saved below: no env overrides
			if err != nil {
				return err
			}

			oldProvider := cfg.EffectiveProvider()
			cfg.ProviderConfig.Provider = config.Provider(provider)

			// Apply optional flags
			authChange := credentialChange{saved: cfg.ProviderConfig.BedrockAuth, savedProfile: cfg.ProviderConfig.AWSProfile, needsAWS: cfg.GitProvider == "codecommit"}
			if setRegion != "" {
				cfg.ProviderConfig.AWSRegion = setRegion
			}
			if setAuthMethod != "" {
				auth, err := config.ParseBedrockAuth(setAuthMethod)
				if err != nil {
					return err
				}
				cfg.ProviderConfig.BedrockAuth, authChange.chosen = auth, auth
			}

			// Pins hold the old provider's model IDs: a switch drops them, and
			// they must not pick the model either.
			if config.Provider(provider) != oldProvider {
				cfg.ProviderConfig.ModelPins = nil
			}
			pins := cfg.ProviderConfig.ModelPins
			droppedPins, droppedNames := dropUnfitPins(pins, config.Provider(provider))

			// Re-resolve default model for new provider
			if setModel != "" {
				// User explicitly set a model — resolve it
				input, err := config.NormalizeModelInput(setModel, config.Provider(provider))
				if err != nil {
					return fmt.Errorf("%w (aliases: %s)", err, aliasList())
				}
				cfg.DefaultModel = config.ResolveModel(input, config.Provider(provider), pins)
				cfg.ModelChosen = true
				if reason := config.RetiredModelReason(cfg.DefaultModel); reason != "" {
					return fmt.Errorf("model %s (aliases: %s)", reason, aliasList())
				}
			} else if config.Provider(provider) != oldProvider {
				cfg.DefaultModel = config.ModelForProvider(cfg.DefaultModel, oldProvider, config.Provider(provider), nil)
			}

			if config.Provider(provider) != oldProvider {
				cfg.ProviderConfig.SmallModel = config.ModelForProvider(cfg.ProviderConfig.SmallModel, oldProvider, config.Provider(provider), nil)
			}

			// Handle --pin
			if setPinFlag {
				cfg.ProviderConfig.ModelPins = map[string]string{}
				for _, a := range config.KnownAliases() {
					switch config.Provider(provider) {
					case config.ProviderBedrock:
						cfg.ProviderConfig.ModelPins[a.Alias] = a.Bedrock
					default:
						cfg.ProviderConfig.ModelPins[a.Alias] = a.Anthropic
					}
				}
			}

			// Sync worker env
			workerVars := config.WorkerEnvVars(&cfg.ProviderConfig, cfg.DefaultModel)

			// Add arch-hub and git token vars if provided
			if setArchHubURL != "" {
				workerVars["ARCH_HUB_BASE_URL"] = setArchHubURL
			}
			if setArchHubRepo != "" {
				workerVars["ARCH_HUB_REPO_NAME"] = setArchHubRepo
			}
			if setGitToken != "" {
				workerVars["GITHUB_TOKEN"] = setGitToken
			}

			installDir := cfg.EffectiveInstallDir()
			dockerDir := "" // stays empty without Docker
			if bootstrap.IsDockerInstall(installDir) {
				dockerDir = filepath.Join(installDir, bootstrap.ComposeSubDir)
			}

			isBedrock := config.Provider(provider) == config.ProviderBedrock
			if isBedrock {
				apiClient, apiErr := getClient()
				authChange.readBefore(dockerDir, apiClient, apiErr)
				authChange.keepProfile(&cfg.ProviderConfig, workerVars)
			}
			keys := keySetup{provider: config.Provider(provider), sameAsOld: config.Provider(provider) == oldProvider, saved: cfg.ProviderConfig, onlySaved: true, composeDir: dockerDir}
			// This command gives what is saved
			keys.urlGiven = workerVars["ANTHROPIC_BASE_URL"] != ""
			keys.keyGiven = workerVars["ANTHROPIC_API_KEY"] != "" && (keys.urlGiven || keys.provider == config.ProviderAnthropic)
			if dockerDir != "" {
				if err := keys.fitWorker(&cfg.ProviderConfig, workerVars, nil); err != nil {
					return err
				}
				keys.say(cfg.ProviderConfig)
				keys.worker = nil // that is worker.env, not what the API has
			}
			if err := config.Save(cfg); err != nil {
				return err
			}

			// Write to worker.env file for Docker installs (offline fallback)
			if bootstrap.IsDockerInstall(installDir) {
				composeDir := filepath.Join(installDir, bootstrap.ComposeSubDir)
				workerEnvPath := filepath.Join(composeDir, "worker.env")
				if config.Provider(provider) == config.ProviderBedrock {
					if setRegion != "" {
						writeComposeVar(composeDir, "AWS_REGION", setRegion)
					} else {
						sayOtherRegion(composeDir, workerVars["AWS_REGION"])
					}
				}
				if !setPinFlag {
					leavePinLines(workerVars, composeDir)
				}
				err := writeWorkerEnvForProvider(workerEnvPath, workerVars, provider, string(oldProvider), droppedPins)
				if err != nil {
					if !flagJSON {
						output.F.Warning(fmt.Sprintf("Could not write worker.env: %v", err))
					}
				} else {
					if !flagJSON {
						output.F.Success(fmt.Sprintf("Worker env vars written to %s", workerEnvPath))
					}
				}
				if isBedrock {
					authChange.finish(cfg.ProviderConfig.BedrockAuth, err)
				}
			} else if !setPinFlag {
				leavePinLines(workerVars, "")
			}

			// For Docker installs with --check, verify the written env file
			// instead of hitting the (possibly crashed) worker container.
			var clientErr error
			checkSkipped := false
			if checkFlag && bootstrap.IsDockerInstall(installDir) {
				composeDir := filepath.Join(installDir, bootstrap.ComposeSubDir)
				workerEnvPath := filepath.Join(composeDir, "worker.env")
				ok, missing := verifyWrittenWorkerEnv(workerEnvPath, workerVars)
				if flagJSON {
					return output.JSON(map[string]any{
						"provider":  provider,
						"model":     cfg.DefaultModel,
						"envCheck":  ok,
						"missing":   missing,
					})
				}
				fmt.Println()
				output.F.Section("Config Verification")
				if ok {
					output.Successf("worker.env contains all expected vars (%d vars)", len(workerVars))
					output.F.Info("Worker env updated. Restart worker to apply: reposwarm restart worker")
				} else {
					output.F.Error(fmt.Sprintf("worker.env missing vars: %s", strings.Join(missing, ", ")))
				}
			} else {
			// Also sync via API if available (non-Docker or no --check)
			var client *api.Client
			client, clientErr = getClient()
			writeErr := clientErr
			if clientErr == nil {
				if dockerDir == "" {
					if err := keys.fitWorker(&cfg.ProviderConfig, workerVars, client); err != nil {
						return err
					}
					keys.say(cfg.ProviderConfig)
				}
				for k, err := range keys.sendWorkerVars(client, workerVars) {
					writeErr = err
					say("warning", fmt.Sprintf("Could not set worker env %s: %v", k, err))
				}
				if keys.unchecked && checkFlag {
					say("note", noInferenceCheck)
					checkFlag, checkSkipped = false, true
				}
			}
			if isBedrock && dockerDir == "" {
				authChange.finish(cfg.ProviderConfig.BedrockAuth, writeErr)
			}
			if clientErr == nil {

				if !bootstrap.IsDockerInstall(installDir) {
					sayWhatASwitchLeaves(client, string(oldProvider), provider, workerVars, writeErr, keys.told)
				}
				// Run inference check if requested (non-Docker only)
				if checkFlag {
					if !flagJSON {
						fmt.Println()
						output.F.Section("Inference Health Check")
						fmt.Print("  Testing model connection... ")
					}

					var inferenceResp struct {
						Success     bool   `json:"success"`
						Provider    string `json:"provider"`
						Model       string `json:"model"`
						AuthMethod  string `json:"authMethod"`
						LatencyMs   int    `json:"latencyMs"`
						Response    string `json:"response"`
						Error       string `json:"error"`
						Hint        string `json:"hint"`
					}

					if err := client.Post(ctx(), "/workers/worker-1/inference-check", nil, &inferenceResp); err != nil {
						if !flagJSON {
							output.F.Println()
							output.F.Warning(fmt.Sprintf("Could not run inference check: %v", err))
						}
					} else {
						if flagJSON {
							return output.JSON(map[string]any{
								"provider":       provider,
								"model":          cfg.DefaultModel,
								"inferenceCheck": inferenceResp.Success,
								"latencyMs":      inferenceResp.LatencyMs,
							})
						} else {
							if inferenceResp.Success {
								output.Successf("✓ inference working (%dms)", inferenceResp.LatencyMs)
							} else {
								output.F.Println()
								output.F.Error(fmt.Sprintf("✗ inference failed: %s", inferenceResp.Error))
								if inferenceResp.Hint != "" {
									output.F.Info(fmt.Sprintf("Hint: %s", inferenceResp.Hint))
								}
							}
						}
					}
				}
			}
			}

			if clientErr != nil && !bootstrap.IsDockerInstall(installDir) {
				sayWhatASwitchLeaves(nil, string(oldProvider), provider, workerVars, clientErr, false)
			}

			if flagJSON && !checkFlag {
				result := map[string]any{
					"provider": provider,
					"model":    cfg.DefaultModel,
				}
				if checkSkipped {
					result["inferenceCheck"] = false
				}
				return output.JSON(result)
			}

			if !flagJSON {
				output.Successf("Switched to %s (model: %s)", provider, cfg.DefaultModel)
				if len(droppedNames) > 0 && !setPinFlag {
					next := "Pin again: reposwarm config model pin"
					if len(pins) > 0 {
						next = "The other pins were kept." // pinning again would overwrite them
					}
					output.F.Warning(fmt.Sprintf("Dropped model pins %s cannot use: %s. %s", provider, strings.Join(droppedNames, ", "), next))
				}
				if clientErr == nil || bootstrap.IsDockerInstall(installDir) {
					output.F.Warning("Restart worker to apply: reposwarm restart worker")
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&checkFlag, "check", false, "Run inference health check after switching")
	cmd.Flags().StringVar(&setRegion, "region", "", "AWS region (for bedrock)")
	cmd.Flags().StringVar(&setAuthMethod, "auth-method", "", "Auth method: iam-role, access-keys, profile, sso, api-keys")
	cmd.Flags().StringVar(&setAuthMethod, "auth", "", "Auth method (alias for --auth-method)")
	cmd.Flags().MarkHidden("auth") // Hide from main help to avoid clutter; still works
	cmd.Flags().StringVar(&setModel, "model", "", "Model alias or full ID")
	cmd.Flags().BoolVar(&setPinFlag, "pin", false, "Pin resolved model aliases to specific versions")
	cmd.Flags().StringVar(&setArchHubURL, "arch-hub-url", "", "Architecture hub base URL (e.g. https://github.com/my-org)")
	cmd.Flags().StringVar(&setArchHubRepo, "arch-hub-repo", "", "Architecture hub repo name (default: architecture-hub)")
	cmd.Flags().StringVar(&setGitToken, "github-token", "", "GitHub token for repo access")
	return cmd
}

// dropUnfitPins deletes the pins the provider cannot use. It returns them as
// alias to model ID, and as sorted "alias=ID" texts.
func dropUnfitPins(pins map[string]string, provider config.Provider) (dropped map[string]string, names []string) {
	dropped = map[string]string{}
	for alias, id := range pins {
		if !pinFitsProvider(id, provider) {
			delete(pins, alias)
			dropped[alias] = id
			names = append(names, alias+"="+id)
		}
	}
	sort.Strings(names)
	return dropped, names
}

// leavePinLines takes out of vars, the values to send, the pins that may be set
// by hand in the worker: with Docker those that have a line in worker.env,
// behind the API (composeDir "") all of them. Only --pin replaces those.
func leavePinLines(vars map[string]string, composeDir string) {
	var lines map[string]string
	if composeDir != "" {
		lines = readEnvLines(filepath.Join(composeDir, "worker.env"))
	}
	for key := range vars {
		_, inWorker := lines[key]
		if _, isPin := pinLineAlias(key); isPin && (inWorker || composeDir == "") {
			delete(vars, key)
		}
	}
}

// pinFitsProvider reports whether the provider can use a pinned model ID.
// Releases before v1.3.212 could leave the old provider's pins behind, and a
// pinned model can be retired since.
func pinFitsProvider(id string, provider config.Provider) bool {
	if id == "" || config.RetiredModelReason(id) != "" {
		return false
	}
	switch provider {
	case config.ProviderBedrock:
		return !strings.HasPrefix(id, "claude-")
	case config.ProviderAnthropic:
		return !strings.HasPrefix(id, "arn:") && !strings.Contains(id, "anthropic.claude-")
	}
	return true // a LiteLLM proxy names its own models
}

func newProviderShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show current provider configuration",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}

			pc := cfg.ProviderConfig
			provider := cfg.EffectiveProvider()
			model := cfg.EffectiveModel()

			// Check worker env via API for validation
			var workerProvider string
			client, clientErr := getClient()
			if clientErr == nil {
				var envResp struct {
					Entries []struct {
						Key   string `json:"key"`
						Value string `json:"value"`
						Set   bool   `json:"set"`
					} `json:"entries"`
				}
				if err := client.Get(ctx(), "/workers/worker-1/env?reveal=true", &envResp); err == nil {
					for _, e := range envResp.Entries {
						if e.Key == "CLAUDE_CODE_USE_BEDROCK" && e.Set && e.Value == "1" {
							workerProvider = "bedrock"
						}
						if e.Key == "ANTHROPIC_BASE_URL" && e.Set {
							workerProvider = "litellm"
						}
					}
					if workerProvider == "" {
						workerProvider = "anthropic"
					}
				}
			}

			if flagJSON {
				result := map[string]any{
					"provider":    string(provider),
					"model":       model,
					"awsRegion":   pc.AWSRegion,
					"proxyUrl":    config.RedactURL(pc.ProxyURL),
					"smallModel":  pc.SmallModel,
					"modelPins":   pc.ModelPins,
				}
				if provider == config.ProviderBedrock {
					bedrockAuth := pc.BedrockAuth
					if bedrockAuth == "" {
						bedrockAuth = config.BedrockAuthIAMRole
					}
					result["bedrockAuth"] = string(bedrockAuth)
					if pc.AWSProfile != "" {
						result["awsProfile"] = pc.AWSProfile
					}
				}
				if workerProvider != "" {
					result["workerProvider"] = workerProvider
				}
				return output.JSON(result)
			}

			F := output.F
			F.Section("Provider Configuration")
			F.KeyValue("Provider", string(provider))

			// Show auth method for Bedrock
			if provider == config.ProviderBedrock {
				authMethod := pc.BedrockAuth
				if authMethod == "" {
					authMethod = config.BedrockAuthIAMRole // default
				}
				F.KeyValue("Auth Method", string(authMethod))
			}

			F.KeyValue("Model", model)

			switch provider {
			case config.ProviderBedrock:
				F.KeyValue("AWS Region", orDefault(pc.AWSRegion, "us-east-1"))
				if pc.BedrockAuth == config.BedrockAuthProfile || pc.BedrockAuth == config.BedrockAuthSSO {
					F.KeyValue("AWS Profile", orDefault(pc.AWSProfile, "(not set)"))
				}
			case config.ProviderLiteLLM:
				F.KeyValue("Proxy URL", orDefault(config.RedactURL(pc.ProxyURL), "(not set)"))
				if pc.ProxyKey != "" {
					F.KeyValue("Proxy Key", config.MaskedToken(pc.ProxyKey))
				}
			}

			if pc.SmallModel != "" {
				F.KeyValue("Small Model", pc.SmallModel)
			}

			if len(pc.ModelPins) > 0 {
				F.Println()
				F.Section("Model Pins")
				for alias, id := range pc.ModelPins {
					F.KeyValue(alias, id)
				}
			}

			// Drift check
			if workerProvider != "" && workerProvider != string(provider) {
				F.Println()
				F.Warning(fmt.Sprintf("⚠ Config drift: CLI says '%s' but worker is running '%s'", provider, workerProvider))
				F.Info("Run: reposwarm restart worker")
			}

			// Environment validation
			if clientErr == nil {
				var envResp struct {
					Entries []struct {
						Key   string `json:"key"`
						Value string `json:"value"`
						Set   bool   `json:"set"`
					} `json:"entries"`
				}
				if err := client.Get(ctx(), "/workers/worker-1/env?reveal=true", &envResp); err == nil {
					// Build current env map
					currentEnv := make(map[string]string)
					for _, e := range envResp.Entries {
						if e.Set {
							currentEnv[e.Key] = e.Value
						}
					}

					// Validate environment
					validation := config.ValidateWorkerEnv(&pc, currentEnv)

					F.Println()
					F.Section("Environment Validation")

					// Show required env vars and their status
					reqs := config.RequiredEnvVars(&pc)
					for _, req := range reqs {
						if !req.Required {
							continue // Skip optional vars in display
						}

						val, hasKey := currentEnv[req.Key]
						// Check alternatives
						if !hasKey || val == "" {
							for _, alt := range req.Alts {
								if altVal, hasAlt := currentEnv[alt]; hasAlt && altVal != "" {
									hasKey = true
									val = altVal
									break
								}
							}
						}

						if hasKey && val != "" {
							// For sensitive values, mask them
							displayVal := val
							if strings.Contains(req.Key, "KEY") || strings.Contains(req.Key, "SECRET") || strings.Contains(req.Key, "TOKEN") {
								displayVal = config.MaskedToken(val)
							}
							if req.Key == "ANTHROPIC_BASE_URL" {
								displayVal = config.RedactURL(val) // the proxy URL may hold a password
							}
							// Special handling for CLAUDE_CODE_USE_BEDROCK
							if req.Key == "CLAUDE_CODE_USE_BEDROCK" {
								F.KeyValue(fmt.Sprintf("✓ %s", req.Key), displayVal)
							} else if req.Key == "AWS_REGION" || req.Key == "ANTHROPIC_MODEL" {
								F.KeyValue(fmt.Sprintf("✓ %s", req.Key), displayVal)
							} else {
								F.KeyValue(fmt.Sprintf("✓ %s", req.Key), displayVal)
							}
						} else {
							F.KeyValue(fmt.Sprintf("✗ %s", req.Key), fmt.Sprintf("NOT SET — %s", req.Desc))
						}
					}

					// Special case for IAM role auth - show inherited message
					if pc.Provider == config.ProviderBedrock &&
					   (pc.BedrockAuth == config.BedrockAuthIAMRole || pc.BedrockAuth == "") {
						// Check if we're NOT using access keys
						_, hasAccessKey := currentEnv["AWS_ACCESS_KEY_ID"]
						_, hasSecretKey := currentEnv["AWS_SECRET_ACCESS_KEY"]
						if !hasAccessKey && !hasSecretKey {
							F.KeyValue("✓ AWS credentials", "inherited (IAM role)")
						}
					}

					// Show warnings
					for _, warning := range validation.Warnings {
						F.Warning(warning)
					}

					// Overall status
					if !validation.Valid {
						F.Println()
						F.Error("Environment validation failed. Run 'reposwarm config provider setup' to fix.")
					}
				}
			}

			return nil
		},
	}
	return cmd
}

// ── Prompt helpers ──

func promptString(in *answers, label, defaultVal string) string {
	if defaultVal != "" {
		label += " [" + defaultVal + "]"
	}
	return orDefault(in.ask(label), defaultVal)
}

func promptChoice(in *answers, label string, choices map[string]string, defaultVal string) string {
	for {
		input := in.ask(label)
		if input == "" {
			return defaultVal
		}
		if val, ok := choices[strings.ToLower(input)]; ok {
			return val
		}
		fmt.Printf("    Invalid choice. Try: %s\n", strings.Join(mapKeys(choices), ", "))
	}
}

func mapKeys(m map[string]string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, v := range m {
		if !seen[v] {
			keys = append(keys, v)
			seen[v] = true
		}
	}
	return keys
}

func orDefault(val, def string) string {
	if val == "" {
		return def
	}
	return val
}

// verifyWrittenWorkerEnv checks that a worker.env file contains the expected vars.
// Returns (true, nil) if all expected vars are present, or (false, missingKeys) otherwise.
func verifyWrittenWorkerEnv(envPath string, expected map[string]string) (bool, []string) {
	data, err := os.ReadFile(envPath)
	if err != nil {
		keys := make([]string, 0, len(expected))
		for k := range expected {
			keys = append(keys, k)
		}
		return false, keys
	}

	env := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			env[line[:i]] = line[i+1:]
		}
	}

	var missing []string
	for k, v := range expected {
		got, ok := env[k]
		if !ok || got != v {
			missing = append(missing, k)
		}
	}
	return len(missing) == 0, missing
}

// writeWorkerEnv writes/merges env vars to a worker.env file.
// Existing vars not in the new map are preserved.
func writeWorkerEnv(path string, vars map[string]string) error {
	return writeWorkerEnvForProvider(path, vars, "", "", nil)
}

// providerExclusiveVars maps provider-specific env vars that should be removed
// when switching to a different provider.
var providerExclusiveVars = map[string][]string{
	"bedrock":   {"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_PROVIDER", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE"},
	"anthropic": {"ANTHROPIC_API_KEY"},
	"litellm":   {"ANTHROPIC_BASE_URL"},
}

// writeWorkerEnvForProvider writes/merges env vars to a worker.env file.
// If activeProvider is set, removes exclusive vars from other providers, and
// the model pins that no longer hold: after a change from oldProvider all of
// them, otherwise those in droppedPins (alias to model ID).
// Other existing vars not in the new map are preserved. The user is told which
// keys were removed.
func writeWorkerEnvForProvider(path string, vars map[string]string, activeProvider, oldProvider string, droppedPins map[string]string) error {
	existing := readEnvLines(path)
	removed := map[string]string{}
	saved := savedProviderConfig() // before this command
	changed := activeProvider != oldProvider || activeProvider != providerInFile(existing)
	toAnthropic := activeProvider == string(config.ProviderAnthropic)
	hadKey := unquoted(existing["ANTHROPIC_API_KEY"]) != ""
	hadProxyKey := toAnthropic && holdsProxyKey(existing)
	if hadProxyKey {
		if existing["ANTHROPIC_API_KEY"] != vars["ANTHROPIC_API_KEY"] {
			removed["ANTHROPIC_API_KEY"] = existing["ANTHROPIC_API_KEY"]
		}
		delete(existing, "ANTHROPIC_API_KEY")
	}

	// Remove exclusive vars from other providers
	if activeProvider != "" {
		removeStalePins(existing, activeProvider, oldProvider, droppedPins)

		for prov, exclusiveKeys := range providerExclusiveVars {
			for _, key := range exclusiveKeys {
				value, ok := existing[key]
				if newValue, inNew := vars[key]; inNew {
					// This can replace a value the user set by hand
					isPair := key == "ANTHROPIC_API_KEY" || key == "ANTHROPIC_BASE_URL"
					if ok && value != newValue && (changed || (isPair && !isSavedPairValue(saved, value))) {
						removed[key] = value
					}
				} else if ok && prov != activeProvider {
					removed[key] = value
					delete(existing, key)
				}
			}
		}
	}

	// Merge new vars (overwrite existing)
	for k, v := range vars {
		existing[k] = v
	}

	// Write sorted
	var lines []string
	var keys []string
	for k := range existing {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, fmt.Sprintf("%s=%s", k, existing[k]))
	}

	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		if toAnthropic && !hadKey {
			sayAnthropicKeyNeeded()
		}
		return err
	}
	sayRemovedKeys(removed, activeProvider, activeProvider != oldProvider)
	if toAnthropic && unquoted(existing["ANTHROPIC_API_KEY"]) == "" && !config.IsGateway(unquoted(existing["ANTHROPIC_BASE_URL"])) {
		sayAnthropicKeyNeeded()
	}
	return nil
}

// readEnvLines reads the KEY=value lines of an env file. A file that cannot be
// read counts as empty.
func readEnvLines(path string) map[string]string {
	env := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return env
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			env[line[:i]] = line[i+1:]
		}
	}
	return env
}

// pinLineAlias returns the alias of an ANTHROPIC_DEFAULT_<ALIAS>_MODEL key.
func pinLineAlias(key string) (alias string, isPin bool) {
	rest, hasPrefix := strings.CutPrefix(key, "ANTHROPIC_DEFAULT_")
	alias, hasSuffix := strings.CutSuffix(rest, "_MODEL")
	return strings.ToLower(alias), hasPrefix && hasSuffix
}

// removeStalePins deletes the pin lines that no longer hold: all of them after
// a change of provider, otherwise those that still hold a dropped pin. Any
// other value was set by hand and stays.
func removeStalePins(env map[string]string, activeProvider, oldProvider string, droppedPins map[string]string) {
	// 'config set provider' does not update the file: it can still hold
	// Bedrock's pins when the config names another provider already.
	leftByBedrock := activeProvider != "bedrock" && env["CLAUDE_CODE_USE_BEDROCK"] != ""
	for key, value := range env {
		alias, isPin := pinLineAlias(key)
		if !isPin {
			continue
		}
		dropped, wasDropped := droppedPins[alias]
		if activeProvider != oldProvider || (wasDropped && dropped == value) ||
			(leftByBedrock && !pinFitsProvider(value, config.ProviderAnthropic)) {
			delete(env, key)
		}
	}
}
