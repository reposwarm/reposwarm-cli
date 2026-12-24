package commands

import "github.com/reposwarm/reposwarm-cli/internal/api"

// workerEnvBehindAPI returns what is set in the worker's .env behind the API.
// The API masks the values. A value from the API's own environment does not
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
	if err := client.Get(ctx(), "/workers/worker-1/env", &env); err != nil {
		return nil, err
	}
	masked := map[string]string{}
	for _, entry := range env.Entries {
		if entry.Set && entry.Source == ".env" {
			masked[entry.Key] = entry.Value
		}
	}
	return masked, nil
}
