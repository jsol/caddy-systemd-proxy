package caddysystemdproxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

type serviceConfig struct {
	Domains       []string
	Scheme        string
	TLS           string
	TLSServerName string
}

func readServiceConfig(paths []string) (serviceConfig, error) {
	cfg := serviceConfig{}
	for _, path := range paths {
		if path == "" {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			return cfg, fmt.Errorf("reading %s: %w", path, err)
		}
		err = parseServiceConfig(f, &cfg)
		f.Close()
		if err != nil {
			return cfg, fmt.Errorf("parsing %s: %w", path, err)
		}
	}
	return cfg, cfg.validate()
}

// Files are applied in systemd's effective FragmentPath/DropInPaths order.
// FQDN is a list: empty assignments reset it; scalar options use the last value.
func parseServiceConfig(r io.Reader, cfg *serviceConfig) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	section, pending := "", ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		line = pending + line
		if strings.HasSuffix(line, `\`) {
			pending = strings.TrimSuffix(line, `\`) + " "
			continue
		}
		pending = ""
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if section != "X-Caddy" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("expected key=value in [X-Caddy]: %q", line)
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "FQDN":
			if value == "" {
				cfg.Domains = nil
			} else {
				cfg.Domains = append(cfg.Domains, strings.Fields(value)...)
			}
		case "UpstreamScheme":
			cfg.Scheme = value
		case "TLS":
			cfg.TLS = value
		case "TLSServerName":
			cfg.TLSServerName = value
		default:
			return fmt.Errorf("unknown [X-Caddy] option %q", key)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if pending != "" {
		return fmt.Errorf("unterminated continuation")
	}
	return nil
}

func (cfg *serviceConfig) validate() error {
	if cfg.Scheme == "" {
		cfg.Scheme = "http"
	}
	if cfg.Scheme != "http" && cfg.Scheme != "https" && cfg.Scheme != "h2c" {
		return fmt.Errorf("UpstreamScheme must be http, https or h2c")
	}
	if cfg.TLS != "" && cfg.TLS != "internal" && cfg.TLS != "off" {
		return fmt.Errorf("TLS must be internal, off or empty (automatic HTTPS)")
	}
	if cfg.TLSServerName != "" {
		if cfg.Scheme != "https" || !validDomain(cfg.TLSServerName, false) {
			return fmt.Errorf("TLSServerName requires UpstreamScheme=https and a DNS hostname")
		}
	}
	seen := make(map[string]bool)
	var domains []string
	for _, domain := range cfg.Domains {
		domain = strings.ToLower(domain)
		if !validDomain(domain, true) {
			return fmt.Errorf("invalid FQDN %q: expected a DNS hostname", domain)
		}
		if !seen[domain] {
			domains = append(domains, domain)
			seen[domain] = true
		}
	}
	cfg.Domains = domains
	return nil
}

func validDomain(domain string, wildcard bool) bool {
	if wildcard {
		domain = strings.TrimPrefix(domain, "*.")
	}
	if len(domain) == 0 || len(domain) > 253 || net.ParseIP(domain) != nil {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func upstreamAddress(address string) (string, error) {
	if strings.ContainsAny(address, "{}\r\n\x00") {
		return "", fmt.Errorf("unsupported listener address %q", address)
	}
	if strings.HasPrefix(address, "/") || strings.HasPrefix(address, "@") {
		return "unix/" + address, nil
	}
	if _, err := strconv.Atoi(address); err == nil {
		address = net.JoinHostPort("127.0.0.1", address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("unsupported TCP listener %q: %w", address, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid listener port %q", port)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if net.ParseIP(strings.Split(host, "%")[0]) == nil {
		return "", fmt.Errorf("unsupported listener host %q", host)
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}
