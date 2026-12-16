package config

import (
	"strings"
	"testing"
)

func TestNormalizeBindAddress(t *testing.T) {
	ok := []struct{ in, want string }{
		{"", "127.0.0.1"},
		{"127.0.0.1", "127.0.0.1"},
		{" 127.0.0.1 ", "127.0.0.1"},
		{"::ffff:127.0.0.1", "127.0.0.1"},
		{"::1", "::1"},
		{"0:0:0:0:0:0:0:1", "::1"},
		{"0.0.0.0", "0.0.0.0"},
	}
	for _, c := range ok {
		got, err := NormalizeBindAddress(c.in)
		if err != nil || got != c.want {
			t.Errorf("NormalizeBindAddress(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{
		"localhost", "LOCALHOST", "::", "[::1]", "127.0.0.1:3000", "127.0.0.2", "192.168.1.5",
		"10.0.0.0/8", "fe80::1%eth0", "fe80::1", "224.0.0.1", "255.255.255.255", "junk", "0",
		"127.1", "127.0.0.1\nX=1", "1.2.3.4",
	} {
		if got, err := NormalizeBindAddress(bad); err == nil {
			t.Errorf("NormalizeBindAddress(%q) = %q, want an error", bad, got)
		}
	}
}

func TestSetBindAddress(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.EffectiveBindAddress() != "127.0.0.1" {
		t.Fatalf("default = %q", cfg.EffectiveBindAddress())
	}
	if err := Set(cfg, "bindAddress", "0.0.0.0"); err != nil || cfg.BindAddress != "0.0.0.0" {
		t.Fatalf("set 0.0.0.0: %v %q", err, cfg.BindAddress)
	}
	if BindAddressIsLocalOnly(cfg.EffectiveBindAddress()) {
		t.Error("0.0.0.0 reported local-only")
	}
	if err := Set(cfg, "bindAddress", "localhost"); err == nil {
		t.Error("localhost accepted")
	}
	if cfg.BindAddress != "0.0.0.0" {
		t.Errorf("refused value changed the config: %q", cfg.BindAddress)
	}
	if err := Set(cfg, "bindAddress", ""); err != nil || cfg.EffectiveBindAddress() != "127.0.0.1" || !BindAddressIsLocalOnly("::1") {
		t.Errorf("reset: %v %q", err, cfg.BindAddress)
	}
	found := false
	for _, k := range ValidKeys() {
		found = found || k == "bindAddress"
	}
	if !found {
		t.Error("bindAddress not in ValidKeys")
	}
}

func TestSetMountAWSDir(t *testing.T) {
	cfg := DefaultConfig()
	for _, c := range []struct{ in, want string }{{"off", "off"}, {"OFF", "off"}, {"auto", ""}, {"", ""}} {
		if err := Set(cfg, "mountAwsDir", c.in); err != nil || cfg.MountAWSDir != c.want {
			t.Errorf("%q: %q %v", c.in, cfg.MountAWSDir, err)
		}
	}
	cfg.MountAWSDir = "off"
	for _, bad := range []string{"no", "false", "0", "on", "yes"} {
		if err := Set(cfg, "mountAwsDir", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if cfg.MountAWSDir != "off" {
		t.Error("a refused value changed the setting")
	}
}

func TestOpenBindWarningSaysNoLogin(t *testing.T) {
	w := OpenBindWarning("0.0.0.0")
	for _, want := range []string{"0.0.0.0", "anyone", "no login", "control"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
}
