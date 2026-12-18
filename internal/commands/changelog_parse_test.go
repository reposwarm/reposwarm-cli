package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// roundTrip lets a function stand in for the network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The release workflow writes each change as a "• " line. getChangelog
// must give those lines back, and nothing else from the release body.
func TestGetChangelogReadsBullets(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"dot bullets, as release.yml writes them",
			"## What's Changed\n\n• fix: a\n• fix: b\n\n---\nInstall: `x`\nUpgrade: `y`\n",
			[]string{"• fix: a", "• fix: b"}},
		{"dash and star bullets",
			"## What's Changed\n\n- fix: a\n* fix: b\n",
			[]string{"- fix: a", "* fix: b"}},
		{"no bullets", "## What's Changed\n\n\n---\nInstall: `x`\n", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			release, _ := json.Marshal(map[string]string{"body": tc.body})
			old := http.DefaultTransport
			http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(release))),
				}, nil
			})
			defer func() { http.DefaultTransport = old }()

			got, err := getChangelog("1.0.0", "1.0.1")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
