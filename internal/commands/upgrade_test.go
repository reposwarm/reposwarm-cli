package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func sumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// fakeRelease serves a binary and (unless sums is nil) a SHA256SUMS file.
func fakeRelease(t *testing.T, bin []byte, sums *string, truncate bool) *ghRelease {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/reposwarm-linux-arm64", func(w http.ResponseWriter, r *http.Request) {
		if truncate {
			w.Header().Set("Content-Length", "999999")
			w.Write(bin[:len(bin)/2])
			return
		}
		w.Write(bin)
	})
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(*sums))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rel := &ghRelease{TagName: "v1.3.200"}
	add := func(name string) {
		rel.Assets = append(rel.Assets, struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		}{name, srv.URL + "/" + name})
	}
	add("reposwarm-linux-arm64")
	if sums != nil {
		add("SHA256SUMS")
	}
	return rel
}

func TestDownloadVerifiedBinary(t *testing.T) {
	bin := []byte("#!/bin/sh\necho reposwarm version 1.3.200\n")
	good := sumHex(bin)
	other := sumHex([]byte("something else"))
	str := func(s string) *string { return &s }

	tests := []struct {
		name     string
		sums     *string
		truncate bool
		wantErr  string // "" = must succeed
	}{
		{"matching line", str(good + "  reposwarm-linux-arm64\n"), false, ""},
		{"binary-mode star and upper-case hash", str(strings.ToUpper(good) + " *reposwarm-linux-arm64\n"), false, ""},
		{"CRLF and extra blanks", str("\r\n" + other + "  reposwarm-darwin-arm64\r\n  " + good + " \t reposwarm-linux-arm64  \r\n"), false, ""},
		{"same line twice", str(good + "  reposwarm-linux-arm64\n" + good + "  reposwarm-linux-arm64\n"), false, ""},
		{"tampered binary", str(other + "  reposwarm-linux-arm64\n"), false, "checksum mismatch"},
		{"no SHA256SUMS asset", nil, false, "has no SHA256SUMS"},
		{"no line for this binary", str(good + "  reposwarm-linux-amd64\n"), false, "no line for reposwarm-linux-arm64"},
		{"name is only a prefix", str(good + "  reposwarm-linux-arm64.old\n"), false, "no line"},
		{"empty sums file", str(""), false, "no line"},
		{"short hash", str(good[:63] + "  reposwarm-linux-arm64\n"), false, "bad hash"},
		{"conflicting lines", str(good + "  reposwarm-linux-arm64\n" + other + "  reposwarm-linux-arm64\n"), false, "different hashes"},
		{"download cut short", str(good + "  reposwarm-linux-arm64\n"), true, "unexpected EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rel := fakeRelease(t, bin, tt.sums, tt.truncate)
			_, binURL, err := rel.binaryFor("linux", "arm64")
			if err != nil {
				t.Fatal(err)
			}
			path, err := downloadVerifiedBinary(rel, binURL, "reposwarm-linux-arm64")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				defer os.Remove(path)
				got, _ := os.ReadFile(path)
				if string(got) != string(bin) {
					t.Fatalf("downloaded bytes differ")
				}
				return
			}
			if err == nil {
				os.Remove(path)
				t.Fatalf("want error containing %q, got success", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
			if path != "" {
				t.Fatalf("a refused download must not leave a file, got %q", path)
			}
		})
	}
}

func TestBinaryForWrongArch(t *testing.T) {
	rel := fakeRelease(t, []byte("x"), nil, false)
	if _, _, err := rel.binaryFor("darwin", "amd64"); err == nil || !strings.Contains(err.Error(), "reposwarm-darwin-amd64") {
		t.Fatalf("want no-binary error, got %v", err)
	}
}
