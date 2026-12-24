package commands

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// workerEnvAPI fakes the API of an install without Docker. It keeps the
// worker env values it is sent and returns a function that gives its pins.
func workerEnvAPI(t *testing.T) func() map[string]string {
	t.Helper()
	var mu sync.Mutex
	pins := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/workers/worker-1/env/")
		if _, isPin := pinLineAlias(key); isPin && r.Method == http.MethodPut {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("PUT %s: %v", key, err)
			}
			mu.Lock()
			pins[key] = body["value"]
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")
	config.ResetProvidersCache()
	t.Cleanup(config.ResetProvidersCache)
	writeTestConfig(t, map[string]any{
		"apiUrl": srv.URL, "apiToken": "tok", "installDir": t.TempDir(),
		"providerConfig": map[string]any{"provider": "bedrock"},
	})
	return func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(pins)
	}
}

// Without Docker the worker's pins live behind the API, where the user can
// change one by hand. Only a command that pins may send pins there.
func TestOnlyPinningSendsPinsToTheAPI(t *testing.T) {
	const hand = "us.anthropic.claude-sonnet-4-6"
	pinned := map[string]string{
		opusLine:   config.ResolveModel("opus", config.ProviderBedrock, nil),
		sonnetLine: config.ResolveModel("sonnet", config.ProviderBedrock, nil),
		haikuLine:  config.ResolveModel("haiku", config.ProviderBedrock, nil),
	}
	byHand := maps.Clone(pinned)
	byHand[sonnetLine] = hand

	pin := []string{"config", "model", "pin"}
	setByHand := []string{"config", "worker-env", "set", sonnetLine, hand}
	tests := []struct {
		name string
		cmds [][]string
		want map[string]string
	}{
		{"a new region", [][]string{pin, setByHand, {"config", "provider", "set", "bedrock", "--region", "us-west-2"}}, byHand},
		{"a new model", [][]string{pin, setByHand, {"config", "provider", "set", "bedrock", "--model", "opus"}}, byHand},
		{"json output", [][]string{pin, setByHand, {"config", "provider", "set", "bedrock", "--json"}}, byHand},
		{"another provider", [][]string{pin, setByHand, {"config", "provider", "set", "anthropic"}}, byHand},
		{"set --pin", [][]string{pin, setByHand, {"config", "provider", "set", "bedrock", "--pin"}}, pinned},
		{"another provider and back with --pin", [][]string{
			{"config", "provider", "set", "anthropic"},
			{"config", "provider", "set", "bedrock", "--pin"},
		}, pinned},
		{"model pin", [][]string{pin, setByHand, pin}, pinned},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pins := workerEnvAPI(t)
			for _, args := range tc.cmds {
				if _, err := runCmd(t, args...); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
			}
			if got := pins(); !maps.Equal(got, tc.want) {
				t.Errorf("pins behind the API = %v, want %v", got, tc.want)
			}
		})
	}
}
