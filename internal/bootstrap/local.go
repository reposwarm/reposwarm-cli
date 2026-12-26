package bootstrap

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// Config is a subset of the full CLI config used by SetupLocal.
// Avoids importing the config package (which would create a cycle).
type Config struct {
	WorkerRepoURL   string
	APIRepoURL      string
	UIRepoURL       string
	DynamoDBTable   string
	DefaultModel    string
	TemporalPort    string
	TemporalUIPort  string
	APIPort         string
	UIPort          string
	Region          string
	BindAddress     string            // host IP for the API and web page ports ("" = 127.0.0.1)
	MountAWSDir     string            // "off" never mounts ~/.aws into the worker; "" / "auto" when needed
	ProviderEnvVars map[string]string // Provider-specific env vars (CLAUDE_CODE_USE_BEDROCK, CLAUDE_PROVIDER, etc.)
	Provider        config.ProviderConfig // what the user saved; ProviderEnvVars can hold a key of the shell
	ReplaceInstall  bool              // SetupLocal first removes the containers and data of the install in installDir
}

// LocalSetupResult holds the outcome of each setup step.
type LocalSetupResult struct {
	InstallDir string            `json:"installDir"`
	Token      string            `json:"token"`
	Steps      []LocalStepResult `json:"steps"`
	Success    bool              `json:"success"`
}

// LocalStepResult is one step in the setup process.
type LocalStepResult struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // ok, fail, skip
	Message string `json:"message,omitempty"`
}

// Printer abstracts formatted output so SetupLocal doesn't depend on the output package.
type Printer interface {
	Section(title string)
	Info(msg string)
	Success(msg string)
	Warning(msg string)
	Error(msg string)
	Printf(format string, args ...any)
}

// SetupLocal orchestrates a complete local RepoSwarm environment.
// Config values drive repo URLs, ports, table names, and model IDs.
func SetupLocal(env *Environment, installDir string, cfg *Config, printer Printer) (*LocalSetupResult, error) {
	result := &LocalSetupResult{InstallDir: installDir}

	// These would point every docker compose call at another project.
	os.Unsetenv("COMPOSE_FILE")
	os.Unsetenv("COMPOSE_PROJECT_NAME")

	// Before anything is written, stopped or removed.
	if err := checkInstallFolder(installDir); err != nil {
		result.Steps = append(result.Steps, LocalStepResult{"install-folder", "fail", err.Error()})
		return result, err
	}

	if err := checkArchHub(installDir, cfg.ReplaceInstall); err != nil {
		result.Steps = append(result.Steps, LocalStepResult{"arch-hub", "fail", err.Error()})
		return result, err
	}

	// Before the log and every other file: a taken port must change nothing.
	if len(env.MissingDeps()) == 0 {
		if err := checkPortsFree(installDir, cfg, printer); err != nil {
			result.Steps = append(result.Steps, LocalStepResult{"ports", "fail", err.Error()})
			return result, err
		}
	}

	// Initialize install log
	log := NewInstallLog(installDir)
	defer func() {
		log.Close()
		printer.Printf("\n  📄 Full install log: %s\n\n", log.Path())
	}()

	// Log config
	log.Section("Configuration")
	log.Info(fmt.Sprintf("installDir: %s", installDir))
	log.Info(fmt.Sprintf("region: %s", cfg.Region))
	log.Info(fmt.Sprintf("model: %s", cfg.DefaultModel))
	log.Info(fmt.Sprintf("apiPort: %s", cfg.APIPort))
	log.Info(fmt.Sprintf("uiPort: %s", cfg.UIPort))
	log.Info(fmt.Sprintf("temporalPort: %s", cfg.TemporalPort))
	log.Info(fmt.Sprintf("workerRepoURL: %s", cfg.WorkerRepoURL))
	log.Info(fmt.Sprintf("apiRepoURL: %s", cfg.APIRepoURL))
	log.Info(fmt.Sprintf("uiRepoURL: %s", cfg.UIRepoURL))

	// Step 0: Check prerequisites
	log.Section("Prerequisites")
	printer.Section("Checking prerequisites")
	if missing := env.MissingDeps(); len(missing) > 0 {
		for _, dep := range missing {
			printer.Error(fmt.Sprintf("Missing: %s", dep))
			log.Error(fmt.Sprintf("Missing prerequisite: %s", dep))
		}
		result.Steps = append(result.Steps, LocalStepResult{"prerequisites", "fail", "missing: " + strings.Join(missing, ", ")})
		return result, fmt.Errorf("missing prerequisites: %s — install them first", strings.Join(missing, ", "))
	}
	printer.Success("All prerequisites found")
	log.Success("All prerequisites found")
	result.Steps = append(result.Steps, LocalStepResult{"prerequisites", "ok", ""})

	// Generate a bearer token for local auth
	token, err := randomHex(32)
	if err != nil {
		return result, fmt.Errorf("generating token: %w", err)
	}
	result.Token = token

	// Step 1: Create directory structure
	printer.Section("Creating directory structure")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		result.Steps = append(result.Steps, LocalStepResult{"directories", "fail", err.Error()})
		return result, fmt.Errorf("creating install directory: %w", err)
	}
	printer.Success(fmt.Sprintf("Install directory: %s", installDir))
	result.Steps = append(result.Steps, LocalStepResult{"directories", "ok", installDir})

	// Step 2: Start all services (Temporal + API + Worker + UI via Docker Compose)
	log.Section("Docker Compose Setup")
	printer.Section("Starting all services (Docker Compose)")
	if err := setupDocker(installDir, cfg, token, printer, log, result); err != nil {
		result.Steps = append(result.Steps, LocalStepResult{"docker-compose", "fail", err.Error()})
		return result, fmt.Errorf("docker compose setup: %w", err)
	}
	result.Steps = append(result.Steps, LocalStepResult{"temporal", "ok", fmt.Sprintf("http://localhost:%s", cfg.TemporalUIPort)})
	result.Steps = append(result.Steps, LocalStepResult{"api", "ok", fmt.Sprintf("http://localhost:%s", cfg.APIPort)})
	result.Steps = append(result.Steps, LocalStepResult{"worker", "ok", ""})
	result.Steps = append(result.Steps, LocalStepResult{"ui", "ok", fmt.Sprintf("http://localhost:%s", cfg.UIPort)})

	// Step 3: Configure CLI
	printer.Section("Configuring CLI")
	if err := configureCLI(cfg, token); err != nil {
		result.Steps = append(result.Steps, LocalStepResult{"cli-config", "fail", err.Error()})
		return result, fmt.Errorf("CLI configuration: %w", err)
	}
	printer.Success("CLI configured for local API")
	result.Steps = append(result.Steps, LocalStepResult{"cli-config", "ok", ""})

	// Step 7: Verify
	printer.Section("Verifying services")
	verifyResult := verifyServices(cfg, printer)
	result.Steps = append(result.Steps, verifyResult)

	result.Success = verifyResult.Status != "fail"

	// Print summary
	printer.Section("Setup Complete")
	if result.Success {
		printer.Success("RepoSwarm local environment is running!")
	} else {
		printer.Warning("RepoSwarm started with some issues (see above)")
	}
	printer.Printf("\n")
	printer.Printf("  Temporal UI:  http://localhost:%s\n", cfg.TemporalUIPort)
	printer.Printf("  API Server:   http://localhost:%s\n", cfg.APIPort)
	printer.Printf("  UI:           http://localhost:%s\n", cfg.UIPort)
	printer.Printf("\n")
	printer.Printf("  API Token:    %s\n", token)
	printer.Printf("  Logs:         %s/*/*.log\n", installDir)
	printer.Printf("\n")
	printer.Printf("  Try:\n")
	printer.Printf("    reposwarm status\n")
	printer.Printf("    reposwarm repos add is-odd --url https://github.com/jonschlinkert/is-odd --source GitHub\n")
	printer.Printf("    reposwarm investigate is-odd\n")
	printer.Printf("\n")
	printer.Printf("  📖 To query architecture results, install the ask CLI:\n")
	printer.Printf("    curl -fsSL https://raw.githubusercontent.com/reposwarm/ask-cli/main/install.sh | sh\n")
	printer.Printf("    ask setup    # Uses your RepoSwarm provider config\n")
	printer.Printf("\n")

	return result, nil
}

func setupDocker(installDir string, cfg *Config, token string, printer Printer, log *InstallLog, result *LocalSetupResult) error {
	temporalDir := filepath.Join(installDir, ComposeSubDir)
	// Check the settings before anything is stopped or written.
	bind, err := checkStackSettings(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(temporalDir, 0755); err != nil {
		return err
	}

	// Stop any existing compose stack in this directory
	if _, err := os.Stat(filepath.Join(temporalDir, "docker-compose.yml")); err == nil {
		printer.Info("Stopping existing containers...")
		log.RunCmd(temporalDir, "docker", "compose", "down")
	}
	if cfg.ReplaceInstall {
		msg, err := removeOldStack(installDir, log)
		if err != nil {
			return err
		}
		printer.Success(msg)
		log.Success(msg)
		result.Steps = append(result.Steps, LocalStepResult{"old-install", "ok", msg})
	}

	if err := writeLocalStackFiles(temporalDir, bind, cfg, token, os.Getenv, hostAWSDir(), printer, log, result); err != nil {
		return err
	}

	// docker compose up -d
	out, err := log.RunCmd(temporalDir, "docker", "compose", "up", "-d")
	if err != nil {
		return fmt.Errorf("docker compose up failed: %w\n%s", err, string(out))
	}
	printer.Info("Docker containers starting...")

	// Wait for Temporal to be ready (up to 60s)
	printer.Info("Waiting for Temporal to be ready (first run may take up to 5 minutes for schema setup)...")
	log.Info("Waiting for Temporal on port " + cfg.TemporalUIPort)
	if err := waitForHTTP(fmt.Sprintf("http://localhost:%s/api/v1/namespaces", cfg.TemporalUIPort), 300*time.Second); err != nil {
		// Check container status for debugging
		statusOut, _ := log.RunCmd(temporalDir, "docker", "compose", "ps", "--format", "{{.Name}}\t{{.Status}}")
		return fmt.Errorf("temporal not ready after 300s: %w\nContainer status:\n%s", err, string(statusOut))
	}
	printer.Success("Temporal is ready")
	log.Success("Temporal is ready")

	// Wait for API to be ready
	printer.Info("Waiting for API server...")
	log.Info("Waiting for API on port " + cfg.APIPort)
	if err := waitForHTTP(fmt.Sprintf("http://localhost:%s/v1/health", cfg.APIPort), 120*time.Second); err != nil {
		statusOut, _ := log.RunCmd(temporalDir, "docker", "compose", "ps", "--format", "{{.Name}}\t{{.Status}}")
		logsOut, _ := log.RunCmd(temporalDir, "docker", "compose", "logs", "api", "--tail", "30")
		return fmt.Errorf("API not ready after 120s: %w\nContainer status:\n%s\nAPI logs:\n%s", err, string(statusOut), string(logsOut))
	}
	printer.Success("API server is ready")
	log.Success("API server is ready")

	// Wait for UI to be ready
	printer.Info("Waiting for UI...")
	log.Info("Waiting for UI on port " + cfg.UIPort)
	if err := waitForHTTP(fmt.Sprintf("http://localhost:%s", cfg.UIPort), 120*time.Second); err != nil {
		printer.Warning("UI not ready yet — may still be starting. Check: docker compose logs ui")
		log.Warning("UI not ready after 120s")
	} else {
		printer.Success("UI is ready")
		log.Success("UI is ready")
	}

	return nil
}

// checkStackSettings validates bindAddress and the API / web page ports and
// returns the normalized bind address.
func checkStackSettings(cfg *Config) (string, error) {
	bind, err := config.NormalizeBindAddress(cfg.BindAddress)
	if err != nil {
		return "", err
	}
	for _, p := range []struct{ name, port string }{{"apiPort", cfg.APIPort}, {"uiPort", cfg.UIPort}} {
		if err := checkPort(p.port); err != nil {
			return "", fmt.Errorf("%s: %w", p.name, err)
		}
	}
	return bind, nil
}

// writeLocalStackFiles writes docker-compose.yml, .env (compose interpolation
// only: token, ports, region; never a credential) and, when the shell has
// real AWS credentials, worker.env. ~/.aws (awsDir) is mounted into the
// worker only when its identity needs it and cfg.MountAWSDir is not "off".
func writeLocalStackFiles(temporalDir, bind string, cfg *Config, token string, getenv func(string) string, awsDir string, printer Printer, log *InstallLog, result *LocalSetupResult) error {
	if !config.BindAddressIsLocalOnly(bind) {
		printer.Warning(config.OpenBindWarning(bind))
		log.Warning("bindAddress " + bind + " publishes the API and web page beyond this machine")
	}

	// Real AWS credentials from the shell go to worker.env, which the API and
	// worker read; nothing is written when there are none.
	hostDir := awsDir
	workerEnvPath := filepath.Join(temporalDir, "worker.env")
	if err := mergeHostAWSIntoWorkerEnv(workerEnvPath, getenv); err != nil {
		return fmt.Errorf("writing worker.env: %w", err)
	}
	workerEnv, err := readEnvFile(workerEnvPath)
	if err != nil {
		return err
	}
	mountMode, err := config.NormalizeMountAWSDir(cfg.MountAWSDir)
	if err != nil {
		return err
	}
	if mountMode == MountAWSDirOff {
		awsDir = ""
	}
	if awsDir != "" {
		if err := checkMountPath(awsDir); err != nil {
			printer.Warning(err.Error() + "; not mounting it into the worker")
			awsDir = ""
		}
	}
	if !workerNeedsAWSDir(workerEnv, awsDir) {
		awsDir = ""
	}

	hub, lost, err := localHub(temporalDir, workerEnv)
	if err != nil {
		return err
	}
	if lost {
		if err := os.MkdirAll(hub.source, 0755); err != nil {
			return fmt.Errorf("creating the folder for the results: %w", err)
		}
		msg := lostHubMessage(hub.source)
		printer.Warning(msg)
		log.Warning(msg)
		result.Steps = append(result.Steps, LocalStepResult{"arch-hub", "ok", msg})
	}

	composePath := filepath.Join(temporalDir, "docker-compose.yml")
	compose := []byte(TemporalComposeLocalWith(ComposeOptions{BindAddress: bind, AWSDir: awsDir, hubMount: hub.lines}))
	portVars := func(k string) (string, bool) {
		if v, ok := os.LookupEnv(k); ok {
			return v, true
		}
		v, ok := map[string]string{"API_PORT": cfg.APIPort, "UI_PORT": cfg.UIPort}[k]
		return v, ok
	}
	if err := checkSecuredCompose(compose, compose, bind, awsDir != "", &SecureReport{}, portVars); err != nil {
		return err
	}
	if err := writeFileAtomic(composePath, compose, 0644); err != nil {
		return fmt.Errorf("writing docker-compose.yml: %w", err)
	}
	printer.Info("Wrote docker-compose.yml")
	log.Info("Wrote docker-compose.yml to " + composePath)
	if awsDir != "" {
		printer.Warning(AWSMountNotice)
	}

	envVars := []string{
		fmt.Sprintf("API_BEARER_TOKEN=%s", token),
		fmt.Sprintf("API_PORT=%s", cfg.APIPort),
		fmt.Sprintf("UI_PORT=%s", cfg.UIPort),
	}
	envPath := filepath.Join(temporalDir, ".env")
	oldEnv, err := readEnvFile(envPath)
	if err != nil {
		return err
	}
	region, inShell := oldEnv.get("AWS_REGION"), getenv("AWS_REGION")
	if region != "" && inShell != "" && region != inShell {
		msg := fmt.Sprintf("The saved region stays %s. This shell has AWS_REGION=%s, which wins for containers started from it. To change the saved one: reposwarm config worker-env set AWS_REGION %s", region, inShell, inShell)
		printer.Warning(msg)
		log.Warning(msg)
		result.Steps = append(result.Steps, LocalStepResult{"region", "ok", msg})
	}
	if region = cmp.Or(region, inShell); region != "" && !strings.ContainsAny(region, "\r\n") {
		envVars = append(envVars, "AWS_REGION="+region)
	}
	if table := oldEnv.get("DYNAMODB_TABLE"); table != "" {
		envVars = append(envVars, "DYNAMODB_TABLE="+table)
	}
	if old, err := os.ReadFile(envPath); err != nil || !isOurEnv(old) {
		backup, err := setAside(envPath)
		if err != nil {
			return err
		}
		if backup != "" {
			msg := "The old .env has lines of yours. It was kept as " + backup
			printer.Success(msg)
			log.Success(msg)
			result.Steps = append(result.Steps, LocalStepResult{"old-env", "ok", msg})
		}
	}
	if err := writeFileAtomic(envPath, []byte(strings.Join(envVars, "\n")+"\n"), 0600); err != nil {
		return fmt.Errorf("writing .env: %w", err)
	}
	printer.Info("Wrote .env")
	log.Info("Wrote .env to " + envPath)

	if !hasAnyAWSCredentials(getenv, hostDir) && !workerEnv.hasIdentity() {
		printer.Warning("No AWS credentials found (AWS_ACCESS_KEY_ID, AWS_PROFILE or ~/.aws). Bedrock needs them: run 'reposwarm config provider setup'. An instance role is still used if present.")
		log.Warning("no AWS credentials in the shell or ~/.aws")
	}
	return nil
}

// AWSMountNotice is printed whenever ~/.aws is mounted into the worker.
const AWSMountNotice = "~/.aws is mounted read-only into the worker, so it can read every profile and cached SSO token there. Turn this off with: reposwarm config set mountAwsDir off"

func configureCLI(cfg *Config, token string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	configDir := filepath.Join(home, ".reposwarm")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return err
	}
	configContent := fmt.Sprintf(`{
  "apiUrl": "http://localhost:%s/v1",
  "apiToken": "%s",
  "region": "us-east-1",
  "defaultModel": "%s",
  "chunkSize": 10,
  "outputFormat": "pretty"
}
`, cfg.APIPort, token, cfg.DefaultModel)
	return os.WriteFile(filepath.Join(configDir, "config.json"), []byte(configContent), 0600)
}

func verifyServices(cfg *Config, printer Printer) LocalStepResult {
	checks := []struct {
		name string
		url  string
	}{
		{"Temporal", fmt.Sprintf("http://localhost:%s/api/v1/namespaces", cfg.TemporalUIPort)},
		{"DynamoDB Local", "http://localhost:8000"},
		{"API", fmt.Sprintf("http://localhost:%s/v1/health", cfg.APIPort)},
		{"UI", fmt.Sprintf("http://localhost:%s", cfg.UIPort)},
	}

	allOK := true
	var messages []string
	for _, c := range checks {
		resp, err := http.Get(c.url)
		if err != nil {
			printer.Warning(fmt.Sprintf("%s: not responding (%s)", c.name, err))
			messages = append(messages, fmt.Sprintf("%s: fail", c.name))
			allOK = false
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 500 {
			printer.Success(fmt.Sprintf("%s: healthy", c.name))
			messages = append(messages, fmt.Sprintf("%s: ok", c.name))
		} else {
			printer.Warning(fmt.Sprintf("%s: HTTP %d", c.name, resp.StatusCode))
			messages = append(messages, fmt.Sprintf("%s: HTTP %d", c.name, resp.StatusCode))
			allOK = false
		}
	}

	status := "ok"
	if !allOK {
		status = "fail"
	}
	return LocalStepResult{"verify", status, strings.Join(messages, "; ")}
}

// ComposeOptions are the install-specific parts of the generated compose file.
type ComposeOptions struct {
	// BindAddress is the host IP the API and web page are published on,
	// already checked by config.NormalizeBindAddress. "" means 127.0.0.1.
	BindAddress string
	// AWSDir is the host's ~/.aws directory, mounted read-only into the
	// worker so profile and SSO credentials work. "" means no mount. It
	// must pass checkMountPath.
	AWSDir string
	// hubMount is the entry for the folder of a local hub, whole lines. ""
	// means no mount.
	hubMount string
}

// internalBind is where Postgres, Temporal, Temporal UI and DynamoDB Local are
// published. They have no authentication, so they never follow bindAddress.
const internalBind = "127.0.0.1"

// composeHost formats a bind address for a compose "host:port:port" entry.
func composeHost(addr string) string {
	if addr == "" {
		addr = config.DefaultBindAddress
	}
	if strings.Contains(addr, ":") {
		return "[" + addr + "]"
	}
	return addr
}

// workerDummyKey is the worker's DynamoDB Local key id and secret when no
// real credentials resolve. Letters and digits only: DynamoDB Local refuses
// an access key with any other character (UnrecognizedClientException).
const workerDummyKey = "DUMMYFORDYNAMODBLOCALONLY"

// workerCredCheck (run with python -I, so no module in the working
// directory can stand in for boto3) asks the worker image's own boto3 whether the default AWS
// credential chain resolves (env, profile, SSO, credential_process, web
// identity, container and instance role). Exit 0 only for usable keys.
const workerCredCheck = `import sys
try:
    import boto3
    c = boto3.Session().get_credentials()
    sys.exit(0 if c is not None and c.get_frozen_credentials().access_key else 1)
except Exception:
    sys.exit(1)`

// workerCredCheckSeconds caps the check (slow IMDS, slow SSO or STS).
const workerCredCheckSeconds = 8

// workerDummyAWSScript starts the worker. It sets a dummy AWS key pair only
// when the worker's own credential chain resolves nothing (checked with
// boto3, capped at workerCredCheckSeconds) and Bedrock is not selected, so
// the worker's DynamoDB client can sign requests to DynamoDB Local (which
// checks no key). When real credentials resolve, or Bedrock is selected, it
// sets nothing, so a dummy can never hide or override a real setup. Bedrock
// is detected exactly as the worker does (src/worker.py): CLAUDE_PROVIDER is
// "bedrock" or CLAUDE_CODE_USE_BEDROCK is "1".
//
// shortcut: this exists only because the worker image builds its DynamoDB
// client on the default AWS chain; remove it once the worker scopes its own
// dummy to that client when DYNAMODB_ENDPOINT is set (as reposwarm-api does).
// It also hard-codes the image's CMD (python -m investigate_worker).
var workerDummyAWSScript = `bedrock=0
[ "${CLAUDE_PROVIDER:-}" = bedrock ] && bedrock=1
[ "${CLAUDE_CODE_USE_BEDROCK:-}" = 1 ] && bedrock=1
# An empty profile name makes boto3 raise ProfileNotFound; it names nothing.
[ -z "${AWS_PROFILE:-}" ] && unset AWS_PROFILE
[ -z "${AWS_DEFAULT_PROFILE:-}" ] && unset AWS_DEFAULT_PROFILE
# The profile boto3 uses (AWS_DEFAULT_PROFILE wins), safe to print on one line.
p=$(printf '%s' "${AWS_DEFAULT_PROFILE:-${AWS_PROFILE:-}}" | tr -d '\r\n')
rc=0
timeout ` + fmt.Sprint(workerCredCheckSeconds) + ` python -I -c '` + workerCredCheck + `' >/dev/null 2>&1 || rc=$?
[ "$rc" = 124 ] && echo "reposwarm: the AWS credential check did not finish within ` + fmt.Sprint(workerCredCheckSeconds) + ` s" >&2
dummy=0
if [ "$rc" = 0 ]; then
  :
elif [ -n "${AWS_ACCESS_KEY_ID:-}" ] && [ -n "${AWS_SECRET_ACCESS_KEY:-}" ] && [ -n "$p" ]; then
  # A full key pair comes before any profile in boto3's chain; only a profile
  # boto3 cannot load stops it, so drop the profile and keep the pair.
  printf 'reposwarm: AWS profile %s does not resolve; it is not used for this run, the key pair in worker.env is\n' "$p" >&2
  unset AWS_PROFILE AWS_DEFAULT_PROFILE
elif [ -n "${AWS_ACCESS_KEY_ID:-}" ] || [ -n "${AWS_SECRET_ACCESS_KEY:-}" ]; then
  echo "reposwarm: only half of an AWS key pair is set for the worker (AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are both needed); leaving it as it is, so DynamoDB Local will fail until worker.env is fixed" >&2
elif [ -n "${AWS_BEARER_TOKEN_BEDROCK:-}" ]; then
  echo "reposwarm: Bedrock uses the API key in AWS_BEARER_TOKEN_BEDROCK; setting a dummy AWS key for DynamoDB Local only" >&2
  dummy=1
elif [ "$bedrock" = 1 ]; then
  echo "reposwarm: Bedrock is selected but the worker found no usable AWS credentials (keys, AWS_PROFILE, SSO, ~/.aws, an instance role or a Bedrock API key). Run: reposwarm config provider setup" >&2
else
  echo "reposwarm: the worker found no usable AWS credentials; using a dummy key for DynamoDB Local only" >&2
  dummy=1
fi
if [ "$dummy" = 1 ]; then
  [ -n "$p" ] && printf 'reposwarm: AWS profile %s did not resolve; it is not used for this run (restart the worker once it works)\n' "$p" >&2
  unset AWS_SESSION_TOKEN AWS_PROFILE AWS_DEFAULT_PROFILE
  export AWS_ACCESS_KEY_ID=` + workerDummyKey + ` AWS_SECRET_ACCESS_KEY=` + workerDummyKey + `
fi
exec python -m investigate_worker
`

// TemporalComposeLocal returns the docker-compose YAML for local development
// with the default options (everything on 127.0.0.1, no ~/.aws mount).
func TemporalComposeLocal() string {
	return TemporalComposeLocalWith(ComposeOptions{})
}

// TemporalComposeLocalWith returns the docker-compose YAML for local
// development. Every published port is bound to a host IP: the API and web
// page to opts.BindAddress, everything else to 127.0.0.1. No container gets a
// made-up AWS key: real credentials reach the API and worker only through
// worker.env (and ~/.aws for the worker); see workerDummyAWSScript for the
// one worker-only exception.
func TemporalComposeLocalWith(opts ComposeOptions) string {
	pub := composeHost(opts.BindAddress)
	awsMount := ""
	if opts.AWSDir != "" {
		awsMount = strings.Join(awsMountItem("      ", opts.AWSDir), "\n") + "\n"
	}
	script := "      - |\n"
	for _, line := range strings.Split(strings.TrimRight(workerDummyAWSScript, "\n"), "\n") {
		script += "        " + strings.ReplaceAll(line, "$", "$$") + "\n"
	}
	return `name: reposwarm

services:
  postgres:
    container_name: reposwarm-postgres
    image: postgres:16-alpine
    ports:
      - "` + internalBind + `:5432:5432"
    environment:
      POSTGRES_USER: temporal
      POSTGRES_PASSWORD: temporal
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U temporal"]
      interval: 5s
      timeout: 5s
      retries: 10
    volumes:
      - temporal-data:/var/lib/postgresql/data

  temporal:
    container_name: reposwarm-temporal
    image: temporalio/auto-setup:latest
    ports:
      - "` + internalBind + `:7233:7233"
    environment:
      - DB=postgres12
      - DB_PORT=5432
      - POSTGRES_USER=temporal
      - POSTGRES_PWD=temporal
      - POSTGRES_SEEDS=postgres
      - DYNAMIC_CONFIG_FILE_PATH=config/dynamicconfig/docker.yaml
      - SKIP_DEFAULT_NAMESPACE_CREATION=false
    depends_on:
      postgres:
        condition: service_healthy

  temporal-ui:
    container_name: reposwarm-temporal-ui
    image: temporalio/ui:latest
    ports:
      - "` + internalBind + `:8233:8080"
    environment:
      - TEMPORAL_ADDRESS=temporal:7233
    depends_on:
      - temporal

  dynamodb-local:
    container_name: reposwarm-dynamodb
    image: amazon/dynamodb-local:latest
    ports:
      - "` + internalBind + `:8000:8000"
    user: root
    command: ` + dynamoDBCommandFlow + `
    volumes:
      - dynamodb-data:` + DynamoDBDataDir + `

  api:
    container_name: reposwarm-api
    image: ghcr.io/reposwarm/api:latest
    ports:
      - "` + pub + `:${API_PORT:-3000}:3000"
    env_file:
      - path: ./worker.env
        required: false
    environment:
      - PORT=3000
      - API_BEARER_TOKEN=${API_BEARER_TOKEN}
      - TEMPORAL_SERVER_URL=temporal:7233
      - TEMPORAL_HTTP_URL=http://temporal-ui:8080
      - TEMPORAL_NAMESPACE=default
      - AWS_REGION=${AWS_REGION:-us-east-1}
      - DYNAMODB_ENDPOINT=http://dynamodb-local:8000
      - DYNAMODB_TABLE=${DYNAMODB_TABLE:-reposwarm-cache}
      - REPOSWARM_INSTALL_DIR=/data
    volumes:
      - config-data:/data
    depends_on:
      temporal:
        condition: service_started
      temporal-ui:
        condition: service_started
      dynamodb-local:
        condition: service_started
    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://localhost:3000/v1/health"]
      interval: 10s
      timeout: 5s
      retries: 5

  worker:
    image: ghcr.io/reposwarm/worker:latest
    restart: on-failure
    network_mode: host
    env_file:
      - path: ./worker.env
        required: false
    environment:
      - TEMPORAL_SERVER_URL=localhost:7233
      - TEMPORAL_NAMESPACE=default
      - TEMPORAL_TASK_QUEUE=investigate-task-queue
      - AWS_REGION=${AWS_REGION:-us-east-1}
      - DYNAMODB_ENDPOINT=http://localhost:8000
      - DYNAMODB_TABLE=${DYNAMODB_TABLE:-reposwarm-cache}
      - LOCAL_TESTING=true
    command:
      - /bin/sh
      - -c
` + script + `    volumes:
      - config-data:/data
` + awsMount + `
` + opts.hubMount + `  ui:
    container_name: reposwarm-ui
    image: ghcr.io/reposwarm/ui:latest
    ports:
      - "` + pub + `:${UI_PORT:-3001}:3000"
    environment:
      - TEMPORAL_SERVER_URL=http://temporal-ui:8080
      - AWS_REGION=${AWS_REGION:-us-east-1}
      - API_BEARER_TOKEN=${API_BEARER_TOKEN}
      - REPOSWARM_API_URL=http://api:3000
    depends_on:
      api:
        condition: service_healthy

volumes:
  temporal-data:
  dynamodb-data:
  config-data:
`
}

func waitForHTTP(url string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	client := &http.Client{Timeout: 5 * time.Second}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for %s", url)
		case <-ticker.C:
		}
	}
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// UpdateComposeWorkerMount adds or updates a bind mount for the worker service
// in docker-compose.yml. If a mount with the same containerPath already exists,
// it is replaced; otherwise it is appended.
func UpdateComposeWorkerMount(installDir, hostPath, containerPath string) error {
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	data, err := os.ReadFile(composePath)
	if err != nil {
		return fmt.Errorf("reading docker-compose.yml: %w", err)
	}

	mountLine := fmt.Sprintf("      - %s:%s", hostPath, containerPath)
	lines := strings.Split(string(data), "\n")
	var result []string

	inWorker := false
	inWorkerVolumes := false
	replaced := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		// Detect top-level service keys (2-space indent under services)
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.HasSuffix(trimmed, ":") {
			if inWorkerVolumes && !replaced {
				// Insert mount before leaving worker section
				result = append(result, mountLine)
				replaced = true
			}
			inWorker = trimmed == "worker:"
			inWorkerVolumes = false
		}

		// Detect volumes: key inside worker
		if inWorker && trimmed == "volumes:" {
			inWorkerVolumes = true
			result = append(result, line)
			continue
		}

		// Inside worker volumes section
		if inWorkerVolumes {
			// Check if line is a volume entry (starts with "      - ")
			if strings.HasPrefix(line, "      - ") {
				// Check if this mount targets the same container path
				entry := strings.TrimPrefix(trimmed, "- ")
				parts := strings.SplitN(entry, ":", 2)
				if len(parts) == 2 && parts[1] == containerPath {
					// Replace this line
					result = append(result, mountLine)
					replaced = true
					continue
				}
			} else if trimmed != "" {
				// Exiting volumes section (non-volume line)
				if !replaced {
					result = append(result, mountLine)
					replaced = true
				}
				inWorkerVolumes = false
			}
		}

		result = append(result, line)
	}

	// If we never found a volumes section in worker, we need to add one
	if !replaced {
		// Find the worker service and add volumes section
		var finalResult []string
		inWorker = false
		inserted := false
		for i := 0; i < len(result); i++ {
			line := result[i]
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.HasSuffix(trimmed, ":") {
				if inWorker && !inserted {
					finalResult = append(finalResult, "    volumes:")
					finalResult = append(finalResult, mountLine)
					inserted = true
				}
				inWorker = trimmed == "worker:"
			}
			finalResult = append(finalResult, line)
		}
		if inWorker && !inserted {
			finalResult = append(finalResult, "    volumes:")
			finalResult = append(finalResult, mountLine)
		}
		result = finalResult
	}

	return os.WriteFile(composePath, []byte(strings.Join(result, "\n")), 0644)
}

// RemoveComposeWorkerMount removes a bind mount targeting the given containerPath
// from the worker service in docker-compose.yml.
func RemoveComposeWorkerMount(installDir, containerPath string) error {
	composePath := filepath.Join(installDir, ComposeSubDir, "docker-compose.yml")
	data, err := os.ReadFile(composePath)
	if err != nil {
		return fmt.Errorf("reading docker-compose.yml: %w", err)
	}

	lines := strings.Split(string(data), "\n")
	var result []string

	inWorker := false
	inWorkerVolumes := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Detect top-level service keys
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.HasSuffix(trimmed, ":") {
			inWorker = trimmed == "worker:"
			inWorkerVolumes = false
		}

		if inWorker && trimmed == "volumes:" {
			inWorkerVolumes = true
			result = append(result, line)
			continue
		}

		if inWorkerVolumes {
			if strings.HasPrefix(line, "      - ") {
				entry := strings.TrimPrefix(trimmed, "- ")
				parts := strings.SplitN(entry, ":", 2)
				if len(parts) == 2 && parts[1] == containerPath {
					// Skip this line (remove the mount)
					continue
				}
			} else if trimmed != "" {
				inWorkerVolumes = false
			}
		}

		result = append(result, line)
	}

	return os.WriteFile(composePath, []byte(strings.Join(result, "\n")), 0644)
}
