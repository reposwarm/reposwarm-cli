package bootstrap

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteComposeEnv(t *testing.T) {
	tests := []struct {
		name, before, value, want string
		fails                     bool
	}{
		{"no file", "", "eu-west-1", "AWS_REGION=eu-west-1\n", false},
		{"other lines stay", "# note\nA=b\n\nC=$D\n", "eu-west-1", "# note\nA=b\n\nC=$D\nAWS_REGION=eu-west-1\n", false},
		{"every old line goes", "AWS_REGION=a\nA=b\nexport AWS_REGION=c\n", "eu-west-1", "AWS_REGION=eu-west-1\nA=b\n", false},
		{"a later line uses it", "AWS_REGION=a\nURL=https://x.$AWS_REGION.y\n", "eu-west-1", "AWS_REGION=eu-west-1\nURL=https://x.$AWS_REGION.y\n", false},
		{"windows line ends", "A=b\r\n", "eu-west-1", "A=b\r\nAWS_REGION=eu-west-1\r\n", false},
		{"removed", "A=b\nAWS_REGION=a\n", "", "A=b\n", false},
		{"a value over two lines", "A=\"b\nc\"\n", "eu-west-1", "A=\"b\nc\"\n", true},
		{"a value that adds a line", "A=b\n", "x\nAPI_BEARER_TOKEN=y", "A=b\n", true},
		{"a value compose would fill in", "A=b\n", "$HOME", "A=b\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			real := filepath.Join(t.TempDir(), "real.env")
			if tc.before != "" {
				if err := os.WriteFile(real, []byte(tc.before), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, filepath.Join(dir, ".env")); err != nil {
					t.Fatal(err)
				}
			}
			if err := WriteComposeEnv(dir, "AWS_REGION", tc.value); (err != nil) != tc.fails {
				t.Fatalf("error = %v, want one: %v", err, tc.fails)
			}
			got, err := os.ReadFile(filepath.Join(dir, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf(".env = %q, want %q", got, tc.want)
			}
			if tc.before == "" {
				return
			}
			if behind, _ := os.ReadFile(real); string(behind) != tc.want {
				t.Errorf("the file behind the link = %q, want %q", behind, tc.want)
			}
		})
	}
}
