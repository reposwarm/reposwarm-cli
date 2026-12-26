package commands

import (
	"path/filepath"

	"github.com/reposwarm/reposwarm-cli/internal/api"
	"github.com/reposwarm/reposwarm-cli/internal/bootstrap"
	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// workerEnvBehindAPI returns what is set in the worker's .env behind the API.
// It shows settings such as AWS_PROFILE in full and masks the keys (an old or
// strict one masks all). A value from the API's own environment does not
// count: the API cannot remove it.
func workerEnvBehindAPI(client *api.Client) (map[string]string, error) {
	var env struct {
		Entries []struct {
			Key    string `json:"key"`
			Value  string `json:"value"`
			Source string `json:"source"`
			Set    bool   `json:"set"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env?reveal=true", &env); err != nil {
		return nil, err
	}
	found := map[string]string{}
	for _, entry := range env.Entries {
		if entry.Set && entry.Source == ".env" {
			found[entry.Key] = entry.Value
		}
	}
	return found, nil
}

// workerSettings returns the settings that the worker runs with after a restart:
// those in worker.env with Docker, otherwise what the API shows.
func workerSettings(cfg *config.Config) (map[string]string, error) {
	settings := map[string]string{}
	if envPath := dockerWorkerEnvPath(cfg); envPath != "" {
		for name, value := range readEnvLines(envPath) {
			settings[name] = unquoted(value)
		}
		// docker-compose.yml takes the region from .env, whatever worker.env says
		if region, err := bootstrap.ReadComposeEnv(filepath.Dir(envPath), "AWS_REGION"); err == nil {
			settings["AWS_REGION"] = orDefault(region, "us-east-1")
		}
		return settings, nil
	}
	client, err := getClient()
	if err != nil {
		return nil, err
	}
	var env struct {
		Entries []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
			Set   bool   `json:"set"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env?reveal=true", &env); err != nil {
		return nil, err
	}
	for _, entry := range env.Entries {
		if entry.Set {
			settings[entry.Key] = entry.Value
		}
	}
	return settings, nil
}

// providerOfWorker returns the provider that the worker's settings are for. A URL
// is the user's own gateway under anthropic, unless it or its key is the saved
// proxy's.
func providerOfWorker(settings map[string]string, pc *config.ProviderConfig) string {
	provider := providerInFile(settings)
	isProxys := ownerOfURL(settings["ANTHROPIC_BASE_URL"], pc.ProxyURL) == ours ||
		(pc.ProxyKey != pc.APIKey && isSameKey(settings["ANTHROPIC_API_KEY"], pc.ProxyKey))
	if provider == string(config.ProviderLiteLLM) && pc.Provider != config.ProviderLiteLLM && !isProxys {
		return string(config.ProviderAnthropic)
	}
	return provider
}

// isMasked reports whether value is what the API shows instead of a real one.
func isMasked(value string) bool {
	return value == "***" || (len(value) == 11 && value[4:7] == "...")
}

// hiddenForm is what the API shows instead of a key.
func hiddenForm(value string) string {
	if len(value) <= 8 {
		return "***"
	}
	return value[:4] + "..." + value[len(value)-4:]
}
