package config

import (
	"fmt"
	"net"
	"strings"
)

// DefaultBindAddress is the host address the local stack publishes the API
// and web page on. Loopback only: nothing is reachable from another machine.
const DefaultBindAddress = "127.0.0.1"

// EffectiveBindAddress returns the saved bindAddress, or 127.0.0.1.
func (c *Config) EffectiveBindAddress() string {
	if c.BindAddress != "" {
		return c.BindAddress
	}
	return DefaultBindAddress
}

// allowedBindAddresses are the only bindAddress values accepted. The CLI,
// its health checks and the worker reach the stack at localhost, so a single
// LAN address (which localhost cannot reach) is refused: use 0.0.0.0 with a
// host firewall instead.
var allowedBindAddresses = map[string]bool{
	"127.0.0.1": true, // default: this machine only
	"::1":       true, // this machine only, IPv6 loopback
	"0.0.0.0":   true, // every IPv4 interface: other machines can connect
}

// NormalizeBindAddress checks a bindAddress value and returns it in canonical
// form ("" means the default, 127.0.0.1). Host names (even "localhost"),
// ports, brackets, zones, CIDRs and any address outside allowedBindAddresses
// are refused.
func NormalizeBindAddress(value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return DefaultBindAddress, nil
	}
	hint := "use 127.0.0.1 (default, this machine only), ::1, or 0.0.0.0 (all interfaces: other machines can connect)"
	if strings.EqualFold(v, "localhost") {
		return "", fmt.Errorf("bindAddress must be an IP address, not a host name: %s", hint)
	}
	ip := net.ParseIP(v)
	if ip == nil {
		return "", fmt.Errorf("bindAddress %q is not an IP address: %s", value, hint)
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	canon := ip.String()
	if !allowedBindAddresses[canon] {
		return "", fmt.Errorf("bindAddress %q is not supported: %s", value, hint)
	}
	return canon, nil
}

// BindAddressIsLocalOnly reports whether a (normalized) bind address keeps
// the stack unreachable from other machines.
func BindAddressIsLocalOnly(addr string) bool {
	ip := net.ParseIP(addr)
	return ip != nil && ip.IsLoopback()
}

// OpenBindWarning is the warning shown when bindAddress is not loopback.
// NormalizeMountAWSDir checks a mountAwsDir value from the config file or the
// command line: "" or "auto" (mount when the worker needs it) and "off", in
// any case. Anything else is an error, so a typo never mounts ~/.aws.
func NormalizeMountAWSDir(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto":
		return "", nil
	case "off":
		return "off", nil
	}
	return "", fmt.Errorf("mountAwsDir is %q: it must be 'auto' (mount ~/.aws read-only when the worker needs it) or 'off'; fix it with: reposwarm config set mountAwsDir off", v)
}

func OpenBindWarning(addr string) string {
	return fmt.Sprintf("bindAddress is %s: anyone who can reach this machine on the network can use the web page, and through it control the whole stack (repos, runs, settings, worker env) with no login. Use it only behind a firewall you trust; otherwise use 'reposwarm tunnel'.", addr)
}
