package bootstrap

import (
	"errors"
	"fmt"
	"path/filepath"
)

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
	if value == "" {
		f.remove(key)
	} else {
		f.set(key, value)
	}
	return writeFileAtomic(path, f.bytes(), mode)
}

// set puts KEY=VALUE where key is set first, as a later line can use it, and
// drops its other lines. A key that is not there is appended.
func (f *envFile) set(key, value string) {
	at := len(f.lines)
	for i, l := range f.lines {
		if k, _, ok := envLine(l); ok && k == key {
			at = i
			break
		}
	}
	tail := &envFile{lines: f.lines[at:]}
	tail.remove(key)
	f.lines = append(append(f.lines[:at:at], key+"="+value), tail.lines...)
}
