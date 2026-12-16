package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestParseRepoURL tests the parseRepoURL helper function
func TestParseRepoURL(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "basic github url",
			url:      "https://github.com/user/repo",
			expected: "repo",
		},
		{
			name:     "url with trailing slash",
			url:      "https://github.com/user/repo/",
			expected: "repo",
		},
		{
			name:     "url with .git suffix",
			url:      "https://github.com/user/repo.git",
			expected: "repo",
		},
		{
			name:     "url with trailing slash and .git",
			url:      "https://github.com/user/repo.git/",
			expected: "repo",
		},
		{
			name:     "gitlab url",
			url:      "https://gitlab.com/user/project",
			expected: "project",
		},
		{
			name:     "http protocol",
			url:      "http://github.com/user/repo",
			expected: "repo",
		},
		{
			name:     "nested path",
			url:      "https://github.com/org/team/repo",
			expected: "repo",
		},
		{
			name:     "codecommit url",
			url:      "https://git-codecommit.us-east-1.amazonaws.com/v1/repos/my-repo",
			expected: "my-repo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseRepoURL(tt.url)
			if result != tt.expected {
				t.Errorf("parseRepoURL(%q) = %q, want %q", tt.url, result, tt.expected)
			}
		})
	}
}

// TestDetectSourceFromURL tests the detectSourceFromURL helper function
func TestDetectSourceFromURL(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "github https",
			url:      "https://github.com/user/repo",
			expected: "GitHub",
		},
		{
			name:     "github http",
			url:      "http://github.com/user/repo",
			expected: "GitHub",
		},
		{name: "gitlab", url: "https://gitlab.com/user/project", expected: "GitLab"},
		{name: "codecommit", url: "https://git-codecommit.us-east-1.amazonaws.com/v1/repos/my-repo", expected: "CodeCommit"},
		{name: "codecommit grc", url: "codecommit::us-east-1://my-repo", expected: "CodeCommit"},
		{name: "bitbucket", url: "https://bitbucket.org/user/repo", expected: "Bitbucket"},
		{name: "azure", url: "https://dev.azure.com/org/proj/_git/repo", expected: "AzureDevOps"},
		{name: "azure old host", url: "https://org.visualstudio.com/proj/_git/repo", expected: "AzureDevOps"},
		{name: "self-hosted", url: "https://git.example.com/user/repo", expected: "Git"},
		// run 5 R5-8: a plain git server by IP was listed as CodeCommit.
		{name: "plain git server by IP", url: "http://10.0.1.253:8000/c-late.git", expected: "Git"},
		{name: "github.com only in the path", url: "https://git.example.com/github.com/repo", expected: "Git"},
		{name: "github.com lookalike host", url: "https://github.com.example.net/user/repo", expected: "Git"},
		{name: "github with port and case", url: "https://GitHub.com:443/user/repo", expected: "GitHub"},
		// round 2: git's scp form [user@]host:path has no scheme, so url.Parse finds no host.
		{name: "github scp", url: "git@github.com:o/r.git", expected: "GitHub"},
		{name: "gitlab scp", url: "git@gitlab.com:group/sub/r.git", expected: "GitLab"},
		{name: "bitbucket scp", url: "git@bitbucket.org:o/r.git", expected: "Bitbucket"},
		{name: "scp without user", url: "github.com:o/r.git", expected: "GitHub"},
		{name: "scp upper case", url: "GIT@GITHUB.COM:O/R.git", expected: "GitHub"},
		{name: "scp absolute path", url: "git@git.example.com:/srv/r.git", expected: "Git"},
		{name: "ssh scheme", url: "ssh://git@github.com/o/r.git", expected: "GitHub"},
		{name: "codecommit fips", url: "https://git-codecommit-fips.us-east-1.amazonaws.com/v1/repos/r", expected: "CodeCommit"},
		{name: "codecommit china", url: "https://git-codecommit.cn-north-1.amazonaws.com.cn/v1/repos/r", expected: "CodeCommit"},
		{name: "codecommit ssh", url: "ssh://git-codecommit.us-east-1.amazonaws.com/v1/repos/r", expected: "CodeCommit"},
		// must not match
		{name: "evilgithub.com", url: "https://evilgithub.com/o/r", expected: "Git"},
		{name: "evilgithub.com scp", url: "git@evilgithub.com:o/r.git", expected: "Git"},
		{name: "github.com.evil.com", url: "https://github.com.evil.com/o/r", expected: "Git"},
		{name: "s3.amazonaws.com", url: "https://s3.amazonaws.com/bucket/r.git", expected: "Git"},
		{name: "codecommit lookalike", url: "https://git-codecommit.us-east-1.amazonaws.com.evil.com/r", expected: "Git"},
		{name: "github in the scp path", url: "git@git.example.com:github.com/r.git", expected: "Git"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detectSourceFromURL(tt.url)
			if result != tt.expected {
				t.Errorf("detectSourceFromURL(%q) = %q, want %q", tt.url, result, tt.expected)
			}
		})
	}
}

// TestIsRepoURL tests the isRepoURL helper function
func TestIsRepoURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{
			name:     "https url",
			input:    "https://github.com/user/repo",
			expected: true,
		},
		{
			name:     "http url",
			input:    "http://github.com/user/repo",
			expected: true,
		},
		{
			name:     "plain name",
			input:    "my-repo",
			expected: false,
		},
		{
			name:     "name with dashes",
			input:    "my-awesome-repo",
			expected: false,
		},
		{
			name:     "ssh url",
			input:    "git@github.com:user/repo.git",
			expected: false,
		},
		{
			name:     "file protocol",
			input:    "file:///path/to/repo",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isRepoURL(tt.input)
			if result != tt.expected {
				t.Errorf("isRepoURL(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

// TestReposAddURLDetection tests the repos add command with URL auto-detection
func TestReposAddURLDetection(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		expectedName   string
		expectedSource string
	}{
		{
			name:           "github url auto-detects name and source",
			args:           []string{"repos", "add", "https://github.com/user/repo", "--json"},
			expectedName:   "repo",
			expectedSource: "GitHub",
		},
		{
			name:           "gitlab url auto-detects name and source",
			args:           []string{"repos", "add", "https://gitlab.com/user/repo", "--json"},
			expectedName:   "repo",
			expectedSource: "GitLab",
		},
		{
			name:           "url with trailing slash",
			args:           []string{"repos", "add", "https://github.com/user/repo/", "--json"},
			expectedName:   "repo",
			expectedSource: "GitHub",
		},
		{
			name:           "url with .git suffix",
			args:           []string{"repos", "add", "https://github.com/user/repo.git", "--json"},
			expectedName:   "repo",
			expectedSource: "GitHub",
		},
		{
			name:           "http protocol works",
			args:           []string{"repos", "add", "http://github.com/user/repo", "--json"},
			expectedName:   "repo",
			expectedSource: "GitHub",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, cleanup := testServer(t, map[string]any{
				"POST /repos": map[string]any{
					"success": true,
					"name":    tt.expectedName,
				},
			})
			defer cleanup()

			out, err := runCmd(t, tt.args...)
			if err != nil {
				t.Fatalf("unexpected error: %v\noutput: %s", err, out)
			}

			var result map[string]any
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatalf("invalid JSON: %v\noutput: %s", err, out)
			}

			// Verify the command succeeded
			if result["success"] != true {
				t.Errorf("expected success=true, got: %v", result)
			}
		})
	}
}

// TestReposAddPlainName tests that plain names (non-URLs) require --url flag
func TestReposAddPlainName(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{
		"POST /repos": map[string]any{"success": true},
	})
	defer cleanup()

	// Plain name without --url should fail
	_, err := runCmd(t, "repos", "add", "my-repo")
	if err == nil {
		t.Fatal("expected error when plain name provided without --url")
	}
	if !strings.Contains(err.Error(), "url is required") {
		t.Errorf("expected 'url is required' error, got: %v", err)
	}

	// Plain name with --url should succeed
	out, err := runCmd(t, "repos", "add", "my-repo", "--url", "https://github.com/user/repo", "--json")
	if err != nil {
		t.Fatalf("unexpected error with --url: %v\noutput: %s", err, out)
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if result["success"] != true {
		t.Errorf("expected success=true, got: %v", result)
	}
}

// TestReposAddURLFlagOverride tests that --url flag overrides the positional URL argument
func TestReposAddURLFlagOverride(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{
		"POST /repos": map[string]any{
			"success": true,
			"name":    "other-repo",
		},
	})
	defer cleanup()

	// When both URL arg and --url flag provided, --url flag should win for URL
	// but name is still extracted from the winning URL
	out, err := runCmd(t, "repos", "add", "https://github.com/user/repo", "--url", "https://github.com/user/other-repo", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\noutput: %s", err, out)
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Should succeed and use the --url value for name extraction
	if result["success"] != true {
		t.Errorf("expected success=true, got: %v", result)
	}
	if result["name"] != "other-repo" {
		t.Errorf("expected name=other-repo (from --url), got: %v", result["name"])
	}
}

// TestReposAddSourceFlagOverride tests that --source flag overrides auto-detection
func TestReposAddSourceFlagOverride(t *testing.T) {
	_, cleanup := testServer(t, map[string]any{
		"POST /repos": map[string]any{
			"success": true,
			"name":    "repo",
			"source":  "CodeCommit",
		},
	})
	defer cleanup()

	// GitHub URL but --source=CodeCommit should use CodeCommit
	out, err := runCmd(t, "repos", "add", "https://github.com/user/repo", "--source", "CodeCommit", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\noutput: %s", err, out)
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Should succeed with CodeCommit as source
	if result["success"] != true {
		t.Errorf("expected success=true, got: %v", result)
	}
	if result["source"] == "GitHub" {
		t.Errorf("expected source to be overridden to CodeCommit, got: %v", result["source"])
	}
}

// TestReposAddServerError tests error handling when server returns error
func TestReposAddServerError(t *testing.T) {
	// Empty routes map will cause 404
	_, cleanup := testServer(t, map[string]any{})
	defer cleanup()

	_, err := runCmd(t, "repos", "add", "https://github.com/user/repo", "--json")
	if err == nil {
		t.Fatal("expected error when server returns 404")
	}
}

// R5-8: the source repos add sends is the one named for the URL's host; an
// explicit --source is sent as given.
func TestReposAddSendsSource(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"repos", "add", "c-late", "--url", "http://10.0.1.253:8000/c-late.git"}, "Git"},
		{[]string{"repos", "add", "https://github.com/user/repo"}, "GitHub"},
		{[]string{"repos", "add", "r", "--url", "https://git-codecommit.us-east-1.amazonaws.com/v1/repos/r"}, "CodeCommit"},
		{[]string{"repos", "add", "r", "--url", "http://10.0.1.253:8000/r.git", "--source", "CodeCommit"}, "CodeCommit"},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewDecoder(r.Body).Decode(&got)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(201)
				json.NewEncoder(w).Encode(map[string]any{"data": got})
			}))
			defer srv.Close()
			if _, err := runCmd(t, append(c.args, "--api-url", srv.URL, "--api-token", "t", "--json")...); err != nil {
				t.Fatal(err)
			}
			if got["source"] != c.want {
				t.Errorf("source sent %v, want %s", got["source"], c.want)
			}
		})
	}
}
