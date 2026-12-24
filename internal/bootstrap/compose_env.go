package bootstrap

import (
	"errors"
	"fmt"
	"path/filepath"
)

// ComposeDefaults are the worker settings docker-compose.yml passes to the
// containers as ${KEY:-default}, with that default. Compose fills them in from
// the shell or from temporal/.env, and the result wins over worker.env.
var ComposeDefaults = map[string]string{
	"AWS_REGION":     "us-east-1",
	"DYNAMODB_TABLE": "reposwarm-cache",
}

// ReadComposeEnv returns the value of key in the .env of composeDir, "" when
// it is not set there.
func ReadComposeEnv(composeDir, key string) (string, error) {
	f, err := readEnvFile(filepath.Join(composeDir, ".env"))
	if err != nil {
		return "", err
	}
	return f.get(key), nil
}

// WriteComposeEnv sets key in the .env of composeDir, or removes it when value
// is empty. Every other line stays.
func WriteComposeEnv(composeDir, key, value string) error {
	path := filepath.Join(composeDir, ".env")
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target // write the file behind a link, keep the link
	}
	if value != "" && !plainEnvValue(value) {
		return fmt.Errorf("%s has a character that .env cannot hold as it is", key)
	}
	f, err := readEnvFile(path)
	if err != nil {
		return err
	}
	if f.multiLine() {
		return errors.New("it seems to have a value of more than one line")
	}
	mode := fileMode(path, 0600)
	if mode&0o200 == 0 {
		return errors.New("it is read-only")
	}
	f.remove(key)
	if value != "" {
		f.add([2]string{key, value})
	}
	return writeFileAtomic(path, f.bytes(), mode)
}
