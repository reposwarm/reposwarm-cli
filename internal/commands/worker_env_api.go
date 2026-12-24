package commands

import "github.com/reposwarm/reposwarm-cli/internal/api"

// workerEnvKeysBehindAPI returns the keys that are set in the worker's .env
// behind the API. A value from the API's own environment does not count: the
// API cannot remove it.
func workerEnvKeysBehindAPI(client *api.Client) (map[string]bool, error) {
	var env struct {
		Entries []struct {
			Key    string `json:"key"`
			Source string `json:"source"`
			Set    bool   `json:"set"`
		} `json:"entries"`
	}
	if err := client.Get(ctx(), "/workers/worker-1/env", &env); err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for _, entry := range env.Entries {
		if entry.Set && entry.Source == ".env" {
			keys[entry.Key] = true
		}
	}
	return keys, nil
}
