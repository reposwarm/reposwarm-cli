package commands

import "github.com/reposwarm/reposwarm-cli/internal/api"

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
