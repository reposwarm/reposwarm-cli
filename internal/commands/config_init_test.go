package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/reposwarm/reposwarm-cli/internal/config"
)

// initHome gives a throwaway HOME with file as config.json ("" for none) and
// an API that is healthy. %URL% in file is the URL of that API.
func initHome(t *testing.T, file string) (path, apiURL string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"status":"healthy","version":"1.0"}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOSWARM_API_URL", "")
	t.Setenv("REPOSWARM_API_TOKEN", "")

	path = filepath.Join(os.Getenv("HOME"), ".reposwarm", "config.json")
	if file != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(file, "%URL%", srv.URL)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return path, srv.URL
}

// configInit runs 'config init' with what the user types. When the command goes
// on asking it ends the whole test run: the prompts would fill the memory.
func configInit(t *testing.T, typed string) (string, error) {
	t.Helper()
	typeOnStdin(t, typed)
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := runCmd(t, "config", "init")
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-time.After(5 * time.Second):
		panic("config init still asks after the input ended")
	}
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}
	return values
}

const savedSetup = `{"apiUrl":"%URL%","apiToken":"saved-token","region":"eu-west-1","defaultModel":"claude-opus-5-5",
 "modelChosen":true,"chunkSize":7,"outputFormat":"json","installType":"docker","installDir":"/srv/reposwarm",
 "providerConfig":{"provider":"anthropic","apiKey":"saved-key","fromANewerRelease":{"a":1}},
 "gitProvider":"gitlab","dynamodbTable":"mine","apiPort":"3100","fromANewerRelease":[12345678901234567890]}`

func TestConfigInitChangesOnlyWhatIsAnswered(t *testing.T) {
	tests := []struct {
		name  string
		typed string // %URL% is the saved API's URL
		url   string
		token string
	}{
		{"a new token", "\nnew-token\n", "%URL%", "new-token"},
		{"the saved URL typed again, and a new token", "%URL%\nnew-token\n", "%URL%", "new-token"},
		{"another URL and a new token", "%URL%/v1\nnew-token\n", "%URL%/v1", "new-token"},
		{"no line break after the token", "\nnew-token", "%URL%", "new-token"},
		{"Enter twice", "\n\n", "%URL%", "saved-token"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path, apiURL := initHome(t, savedSetup)
			want := readJSONFile(t, path)
			want["apiUrl"] = strings.ReplaceAll(tc.url, "%URL%", apiURL)
			want["apiToken"] = tc.token

			out, err := configInit(t, strings.ReplaceAll(tc.typed, "%URL%", apiURL))

			if err != nil {
				t.Fatal(err)
			}
			if got := readJSONFile(t, path); !reflect.DeepEqual(got, want) {
				t.Errorf("config.json = %v\nwant %v", got, want)
			}
			if data, _ := os.ReadFile(path); !strings.Contains(string(data), "12345678901234567890") {
				t.Errorf("a number of a newer release was rounded:\n%s", data)
			}
			if strings.Contains(out, "saved-token") {
				t.Errorf("the output shows the saved token:\n%s", out)
			}
		})
	}
}

// Go reads a key in any letter case, so an old "apitoken" must not win over
// the new token.
func TestConfigInitReplacesATokenInAnotherLetterCase(t *testing.T) {
	path, _ := initHome(t, `{"apiUrl":"%URL%","apitoken":"saved-token"}`)
	if _, err := configInit(t, "\nnew-token\n"); err != nil {
		t.Fatal(err)
	}
	if got := loadTestConfig(t).APIToken; got != "new-token" {
		data, _ := os.ReadFile(path)
		t.Errorf("token = %q, want the new one:\n%s", got, data)
	}
}

// The saved token belongs to the saved URL.
func TestConfigInitSendsNoSavedTokenToAnotherURL(t *testing.T) {
	path, apiURL := initHome(t, savedSetup)
	before, _ := os.ReadFile(path)
	out, err := configInit(t, apiURL+"/v1\n\n")
	if err == nil || !strings.Contains(out, "API token is required") {
		t.Errorf("error = %v, want the token asked again:\n%s", err, out)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("the config file changed:\n%s", after)
	}
}

func TestConfigInitFirstTime(t *testing.T) {
	for _, file := range []string{"", "null", "{}"} {
		t.Run(file, func(t *testing.T) {
			_, apiURL := initHome(t, file)
			if _, err := configInit(t, apiURL+"\n\nnew-token\n"); err != nil {
				t.Fatal(err)
			}
			want := config.DefaultConfig()
			want.APIUrl, want.APIToken = apiURL, "new-token"
			if got := loadTestConfig(t); !reflect.DeepEqual(got, want) {
				t.Errorf("config = %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestConfigInitStopsWithoutInput(t *testing.T) {
	for _, file := range []string{"", savedSetup, `{"apiUrl":"%URL%"}`} {
		for _, typed := range []string{"", "\n", "http://other:3000/v1\n", "http://other:3000/v1"} {
			t.Run(file+", typed "+typed, func(t *testing.T) {
				path, _ := initHome(t, file)
				before, _ := os.ReadFile(path)
				_, err := configInit(t, typed)
				if err == nil || !strings.Contains(err.Error(), "no input") {
					t.Errorf("error = %v, want one that says there was no input", err)
				}
				if after, _ := os.ReadFile(path); string(after) != string(before) {
					t.Errorf("the config file changed:\n%s", after)
				}
			})
		}
	}
}

func TestConfigInitKeepsAFileItCannotRead(t *testing.T) {
	for _, file := range []string{`{"apiUrl": "x", `, `{"chunkSize":"ten"}`, " "} {
		t.Run(file, func(t *testing.T) {
			path, apiURL := initHome(t, file)
			_, err := configInit(t, apiURL+"\nnew-token\n")
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("error = %v, want one that names %s", err, path)
			}
			if after, _ := os.ReadFile(path); string(after) != file {
				t.Errorf("the config file changed:\n%s", after)
			}
		})
	}
}

// REPOSWARM_API_URL and REPOSWARM_API_TOKEN are for one run.
func TestConfigInitKeepsEnvOverridesOffDisk(t *testing.T) {
	path, _ := initHome(t, savedSetup)
	want := readJSONFile(t, path)
	t.Setenv("REPOSWARM_API_URL", "http://env.example:3000/v1")
	t.Setenv("REPOSWARM_API_TOKEN", "env-token")
	if _, err := configInit(t, "\n\n"); err != nil {
		t.Fatal(err)
	}
	if got := readJSONFile(t, path); !reflect.DeepEqual(got, want) {
		t.Errorf("config.json = %v\nwant %v", got, want)
	}
}

func TestConfigInitSavesNothingWhenTheAPIDoesNotAnswer(t *testing.T) {
	path, _ := initHome(t, savedSetup)
	before, _ := os.ReadFile(path)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if _, err := configInit(t, closed.URL+"\nnew-token\n"); err == nil {
		t.Error("no error for an API that does not answer")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("the config file changed:\n%s", after)
	}
}
