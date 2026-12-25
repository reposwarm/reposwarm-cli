// Package config manages CLI configuration stored in ~/.reposwarm/config.json.
package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GitHub organization and repository constants.
// Change these in ONE place when the org or repo names change.
const (
	GitHubOrg     = "reposwarm"
	GitHubCLIRepo = "reposwarm-cli"
	GitHubAPIRepo = "reposwarm-api"
	GitHubUIRepo  = "reposwarm-ui"
	GitHubCore    = "reposwarm"

	OrgBaseURL = "https://github.com/" + GitHubOrg
	APIBaseURL = "https://api.github.com/repos/" + GitHubOrg

	DefaultCoreRepoURL = OrgBaseURL + "/" + GitHubCore + ".git"
	DefaultAPIRepoURL  = OrgBaseURL + "/" + GitHubAPIRepo + ".git"
	DefaultUIRepoURL   = OrgBaseURL + "/" + GitHubUIRepo + ".git"
	DefaultUIHubURL    = OrgBaseURL + "/" + GitHubUIRepo
	DefaultCLIRepoURL  = OrgBaseURL + "/" + GitHubCLIRepo

	CLIReleasesAPI  = APIBaseURL + "/" + GitHubCLIRepo + "/releases"
	CLIReleasesURL  = DefaultCLIRepoURL + "/releases"

	// Docker Compose constants.
	ComposeProjectName = "reposwarm"  // Docker Compose project name (container prefix)
	ComposeSubDir      = "temporal"   // Subdirectory within installDir for docker-compose.yml
)

// Config holds all CLI configuration.
type Config struct {
	APIUrl       string `json:"apiUrl"`
	APIToken     string `json:"apiToken"`
	Region       string `json:"region"`
	DefaultModel string `json:"defaultModel"`
	// ModelChosen is true when the user set DefaultModel on purpose (see
	// ChosenModel). Only then is it sent with each run.
	ModelChosen  bool   `json:"modelChosen,omitempty"`
	ChunkSize    int    `json:"chunkSize"`
	OutputFormat string `json:"outputFormat"`

	// Provider configuration
	ProviderConfig ProviderConfig `json:"providerConfig,omitempty"`

	// Git provider configuration
	GitProvider string `json:"gitProvider,omitempty"` // github, codecommit, gitlab, azure, bitbucket

	// Local setup defaults (used by 'reposwarm new --local' and guides)
	InstallType    string `json:"installType,omitempty"` // "docker" or "source"
	WorkerRepoURL  string `json:"workerRepoUrl,omitempty"`
	APIRepoURL     string `json:"apiRepoUrl,omitempty"`
	UIRepoURL      string `json:"uiRepoUrl,omitempty"`
	HubURL         string `json:"hubUrl,omitempty"`
	ArchHubURL     string `json:"archHubUrl,omitempty"`
	AskboxURL      string `json:"askboxUrl,omitempty"`
	DynamoDBTable  string `json:"dynamodbTable,omitempty"`
	TemporalPort   string `json:"temporalPort,omitempty"`
	TemporalUIPort string `json:"temporalUiPort,omitempty"`
	APIPort        string `json:"apiPort,omitempty"`
	UIPort         string `json:"uiPort,omitempty"`
	// BindAddress is the host IP the local stack publishes the API and web
	// page on (default 127.0.0.1). Postgres, Temporal, Temporal UI and
	// DynamoDB Local always stay on 127.0.0.1.
	BindAddress    string `json:"bindAddress,omitempty"`
	// MountAWSDir "off" never mounts ~/.aws into the local worker; "" or
	// "auto" mounts it read-only when the worker's identity needs it.
	MountAWSDir    string `json:"mountAwsDir,omitempty"`
	InstallDir     string `json:"installDir,omitempty"`
}

// Effective* methods return the configured value or the built-in default.

func (c *Config) EffectiveWorkerRepoURL() string {
	if c.WorkerRepoURL != "" { return c.WorkerRepoURL }
	return DefaultCoreRepoURL
}

func (c *Config) EffectiveAPIRepoURL() string {
	if c.APIRepoURL != "" { return c.APIRepoURL }
	return DefaultAPIRepoURL
}

func (c *Config) EffectiveUIRepoURL() string {
	if c.UIRepoURL != "" { return c.UIRepoURL }
	return DefaultUIRepoURL
}

func (c *Config) EffectiveHubURL() string {
	if c.HubURL != "" { return c.HubURL }
	return DefaultUIHubURL
}

func (c *Config) EffectiveDynamoDBTable() string {
	if c.DynamoDBTable != "" { return c.DynamoDBTable }
	return "reposwarm-cache"
}

func (c *Config) EffectiveModel() string {
	if c.DefaultModel != "" { return c.DefaultModel }
	return DefaultModelID
}

// builtInDefaultModels are the values a CLI release saved as defaultModel by
// itself, without the user asking: the DefaultConfig value of v1.3.186 and
// earlier (us.anthropic.claude-sonnet-4-6), the current DefaultModelID, and
// what 'config provider set' turned those into when switching provider.
var builtInDefaultModels = map[string]bool{
	DefaultModelID:                   true,
	"us.anthropic.claude-sonnet-5-5": true,
	"us.anthropic.claude-sonnet-4-6": true,
	"claude-sonnet-4-6":              true,
}

// ChosenModel returns the model to send with a run or an ask, or "" when the
// user has not chosen one, so the worker uses its own model.
//
// A saved defaultModel counts as chosen when ModelChosen is set (written by
// 'config model set', 'config set defaultModel', provider setup with a model,
// 'config provider set --model'). A config saved before ModelChosen existed
// has no marker: its defaultModel counts as chosen unless it is one of the
// values a release saved by itself (builtInDefaultModels).
//
// A retired model is never sent, chosen or not: v1.3.186 provider setup saved
// claude-sonnet-4-20250514 without being asked, and the worker rejects it.
func (c *Config) ChosenModel() string {
	m := strings.TrimSpace(c.DefaultModel)
	if m == "" || (!c.ModelChosen && builtInDefaultModels[m]) || RetiredModelReason(m) != "" {
		return ""
	}
	return m
}

// WorkerOwnModel is what the CLI shows when no model is sent with a run.
const WorkerOwnModel = "worker's own model"

// RunModel is the model to send with a run: the --model flag when given,
// else the model the user saved on purpose (ChosenModel), else "" so the
// worker uses its own. notice is set when a saved model is skipped because it
// is retired; the caller prints it.
func (c *Config) RunModel(flag string) (model, notice string) {
	if flag != "" {
		return flag, ""
	}
	if reason := RetiredModelReason(c.DefaultModel); reason != "" {
		return "", fmt.Sprintf("saved model %s, so the %s is used. Fix: reposwarm config model set sonnet", reason, WorkerOwnModel)
	}
	return c.ChosenModel(), ""
}

// ModelLabel names the model a run without --model will use, for display.
func (c *Config) ModelLabel() string {
	if m := c.ChosenModel(); m != "" {
		return m
	}
	return WorkerOwnModel
}

func (c *Config) EffectiveTemporalPort() string {
	if c.TemporalPort != "" { return c.TemporalPort }
	return "7233"
}

func (c *Config) EffectiveTemporalUIPort() string {
	if c.TemporalUIPort != "" { return c.TemporalUIPort }
	return "8233"
}

func (c *Config) EffectiveAPIPort() string {
	if c.APIPort != "" { return c.APIPort }
	return "3000"
}

func (c *Config) EffectiveInstallDir() string {
	if c.InstallDir != "" { return c.InstallDir }
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".reposwarm")
}

func (c *Config) EffectiveUIPort() string {
	if c.UIPort != "" { return c.UIPort }
	return "3001"
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		APIUrl:       "http://localhost:3000/v1",
		Region:       "us-east-1",
		DefaultModel: DefaultModelID,
		ChunkSize:    10,
		OutputFormat: "pretty",
	}
}

// ValidKeys returns the list of settable config keys.
func ValidKeys() []string {
	return []string{
		"apiUrl", "apiToken", "region", "defaultModel", "chunkSize", "outputFormat",
		"installType", "workerRepoUrl", "apiRepoUrl", "uiRepoUrl", "hubUrl", "archHubUrl", "askboxUrl", "dynamodbTable",
		"temporalPort", "temporalUiPort", "apiPort", "uiPort", "bindAddress", "mountAwsDir", "installDir",
		"provider", "awsRegion", "proxyUrl", "proxyKey", "smallModel",
	}
}

// ConfigDir returns the config directory path.
func ConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding home directory: %w", err)
	}
	return filepath.Join(home, ".reposwarm"), nil
}

// ConfigPath returns the config file path.
func ConfigPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Load reads config from disk, falling back to defaults.
// Environment variables REPOSWARM_API_URL and REPOSWARM_API_TOKEN override file values.
// The result is for use in this run. To change the file, use LoadFile.
func Load() (*Config, error) {
	cfg, err := LoadFile()
	if err != nil {
		return nil, err
	}
	applyEnvOverrides(cfg)
	return cfg, nil
}

// LoadFile reads config from disk, falling back to defaults, without the
// environment overrides. Use it to change a key and Save: an override is
// for one run and must not end up in the file.
func LoadFile() (*Config, error) {
	cfg := DefaultConfig()

	path, err := ConfigPath()
	if err != nil {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("reading config: %w", err)
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	return cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if v := os.Getenv("REPOSWARM_API_URL"); v != "" {
		cfg.APIUrl = v
	}
	if v := os.Getenv("REPOSWARM_API_TOKEN"); v != "" {
		cfg.APIToken = v
	}
}

// Save writes config to disk.
func Save(cfg *Config) error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}

	path := filepath.Join(dir, "config.json")
	return os.WriteFile(path, data, 0600)
}

// SaveConnection writes the API URL and token to the config file. Every other
// value in the file stays as it is, also one this version does not know.
func SaveConnection(apiURL, token string) error {
	path, err := ConfigPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg := DefaultConfig()
		cfg.APIUrl, cfg.APIToken = apiURL, token
		return Save(cfg)
	}
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}

	values := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &values); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	if values == nil { // the file holds "null"
		values = map[string]json.RawMessage{}
	}
	for key, value := range map[string]string{"apiUrl": apiURL, "apiToken": token} {
		// LoadFile reads a key in any letter case.
		maps.DeleteFunc(values, func(k string, _ json.RawMessage) bool { return strings.EqualFold(k, key) })
		if values[key], err = json.Marshal(value); err != nil {
			return fmt.Errorf("encoding config: %w", err)
		}
	}
	if data, err = json.MarshalIndent(values, "", "  "); err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	return os.WriteFile(path, data, 0600)
}

// Set updates a single config key.
func Set(cfg *Config, key, value string) error {
	switch key {
	case "apiUrl":
		cfg.APIUrl = value
	case "apiToken":
		cfg.APIToken = value
	case "region":
		cfg.Region = value
	case "defaultModel":
		if strings.TrimSpace(value) == "" {
			// Reset: no model is sent, the worker uses its own.
			cfg.DefaultModel, cfg.ModelChosen = "", false
			return nil
		}
		value, err := NormalizeModelInput(value, cfg.EffectiveProvider())
		if err != nil {
			return fmt.Errorf("defaultModel: %w", err)
		}
		if reason := RetiredModelReason(value); reason != "" {
			return fmt.Errorf("defaultModel: %s (current: %s)", reason, DefaultModelID)
		}
		cfg.DefaultModel, cfg.ModelChosen = value, true
	case "chunkSize":
		var n int
		if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
			return fmt.Errorf("chunkSize must be a number")
		}
		cfg.ChunkSize = n
	case "outputFormat":
		if value != "pretty" && value != "json" {
			return fmt.Errorf("outputFormat must be 'pretty' or 'json'")
		}
		cfg.OutputFormat = value
	case "workerRepoUrl":
		cfg.WorkerRepoURL = value
	case "apiRepoUrl":
		cfg.APIRepoURL = value
	case "uiRepoUrl":
		cfg.UIRepoURL = value
	case "hubUrl":
		cfg.HubURL = value
	case "archHubUrl":
		cfg.ArchHubURL = value
	case "askboxUrl":
		cfg.AskboxURL = value
	case "dynamodbTable":
		cfg.DynamoDBTable = value
	case "temporalPort":
		cfg.TemporalPort = value
	case "temporalUiPort":
		cfg.TemporalUIPort = value
	case "apiPort":
		cfg.APIPort = value
	case "uiPort":
		cfg.UIPort = value
	case "bindAddress":
		addr, err := NormalizeBindAddress(value)
		if err != nil {
			return err
		}
		cfg.BindAddress = addr
	case "mountAwsDir":
		v, err := NormalizeMountAWSDir(value)
		if err != nil {
			return err
		}
		cfg.MountAWSDir = v
	case "installDir":
		cfg.InstallDir = value
	case "installType":
		if value != "docker" && value != "source" {
			return fmt.Errorf("installType must be 'docker' or 'source'")
		}
		cfg.InstallType = value
	case "provider":
		if !IsValidProvider(value) {
			return fmt.Errorf("unknown provider: %s (valid: anthropic, bedrock, litellm)", value)
		}
		// A switch: the saved models and pins are the old provider's IDs.
		if old := cfg.EffectiveProvider(); Provider(value) != old {
			cfg.DefaultModel = ModelForProvider(cfg.DefaultModel, old, Provider(value), nil)
			cfg.ProviderConfig.SmallModel = ModelForProvider(cfg.ProviderConfig.SmallModel, old, Provider(value), nil)
			cfg.ProviderConfig.ModelPins = nil
		}
		cfg.ProviderConfig.Provider = Provider(value)
	case "awsRegion":
		cfg.ProviderConfig.AWSRegion = value
	case "proxyUrl":
		cfg.ProviderConfig.ProxyURL = value
	case "proxyKey":
		cfg.ProviderConfig.ProxyKey = value
	case "smallModel":
		if strings.TrimSpace(value) != "" {
			var err error
			if value, err = NormalizeModelInput(value, cfg.EffectiveProvider()); err != nil {
				return fmt.Errorf("smallModel: %w", err)
			}
		} else {
			value = ""
		}
		if reason := RetiredModelReason(value); reason != "" {
			return fmt.Errorf("smallModel: %s (current: %s)", reason, DefaultSmallModel(cfg.EffectiveProvider()))
		}
		cfg.ProviderConfig.SmallModel = value

	default:
		return fmt.Errorf("unknown config key: %s (valid: %s)", key, strings.Join(ValidKeys(), ", "))
	}
	return nil
}

// RedactURL hides a password in a URL (http://user:pass@host becomes
// http://user:xxxxx@host) so it is safe to print. A user part with no
// password is often a token (https://TOKEN@host), so it is hidden whole
// (https://xxxxx@host). Other URLs are returned as is.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if strings.Contains(raw, "@") {
			// shortcut: unparseable value with userinfo; hide it all rather than guess.
			return "(url hidden: contains '@')"
		}
		return raw
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); !hasPassword {
			u.User = url.User("xxxxx")
		}
	}
	return u.Redacted()
}

// urlInText finds scheme://... runs in free text, up to white space: a
// password may hold ' " < > (Go regexp: linear time).
var urlInText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)

// RedactURLsIn applies RedactURL to every URL inside text, such as an API
// error message, so a password in one is not printed. A run with an '@'
// that does not parse as userinfo (a password holding '/', '?' or '#') is
// hidden whole.
// shortcut: a password holding a space is cut at the space; the part
// after it stays visible.
func RedactURLsIn(text string) string {
	return urlInText.ReplaceAllStringFunc(text, func(m string) string {
		if u, err := url.Parse(m); err == nil && u.User == nil && strings.Contains(m, "@") {
			return "(url hidden: contains '@')"
		}
		return RedactURL(m)
	})
}

// MaskedToken returns a token with most characters replaced by *.
func MaskedToken(token string) string {
	if len(token) <= 8 {
		return "***"
	}
	return "***..." + token[len(token)-6:]
}

// EffectiveProvider returns the configured provider or the default.
func (c *Config) EffectiveProvider() Provider {
	if c.ProviderConfig.Provider != "" {
		return c.ProviderConfig.Provider
	}
	return ProviderAnthropic
}

// IsDockerInstall returns true if the install type is Docker Compose.
func (c *Config) IsDockerInstall() bool {
	return c.InstallType == "docker"
}
