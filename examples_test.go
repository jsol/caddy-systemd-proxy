package caddysystemdproxy

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestExampleConfiguration(t *testing.T) {
	base, err := os.ReadFile("examples/Caddyfile")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("examples/systemd/*.socket")
	if err != nil || len(paths) != 5 {
		t.Fatalf("expected five example sockets: %v, %v", paths, err)
	}
	var services []socketService
	listenStream := regexp.MustCompile(`(?m)^ListenStream=(.+)$`)
	for _, path := range paths {
		cfg, err := readServiceConfig([]string{path})
		if err != nil || len(cfg.Domains) != 1 || cfg.TLS != "off" {
			t.Fatalf("%s: wrong metadata: %#v, %v", path, cfg, err)
		}
		unit, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		match := listenStream.FindSubmatch(unit)
		if len(match) != 2 {
			t.Fatalf("%s: expected one ListenStream", path)
		}
		upstream, err := upstreamAddress(string(match[1]))
		if err != nil {
			t.Fatal(err)
		}
		services = append(services, socketService{Name: filepath.Base(path), Config: cfg, Upstreams: []string{upstream}})
	}
	config, err := generateListenerConfig(base, "examples/Caddyfile", services, frontendListeners{HTTP: []int{3}})
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Listen    []string `json:"listen"`
					AutoHTTPS struct {
						Disable bool `json:"disable"`
					} `json:"automatic_https"`
				} `json:"servers"`
			} `json:"http"`
			TLS json.RawMessage `json:"tls"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(config, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Apps.HTTP.Servers) != 1 || len(parsed.Apps.TLS) != 0 {
		t.Fatalf("expected one HTTP server and no TLS app: %s", config)
	}
	for _, server := range parsed.Apps.HTTP.Servers {
		if len(server.Listen) != 1 || server.Listen[0] != "fd/3" || !server.AutoHTTPS.Disable {
			t.Fatalf("expected HTTP-only inherited descriptor: %s", config)
		}
	}
	for _, service := range services {
		for _, value := range append(service.Config.Domains, service.Upstreams...) {
			if !bytes.Contains(config, []byte(`"`+value+`"`)) {
				t.Errorf("generated configuration lacks %q", value)
			}
		}
	}
}

func TestExampleUnitFiles(t *testing.T) {
	analyze, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("systemd-analyze is needed to validate example units")
	}

	var paths []string
	for _, pattern := range []string{"examples/systemd/*.*", "examples/systemd/frontend/*.*", "examples/systemd/frontend/https/*.*"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, matches...)
	}
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var units []string
	for _, path := range paths {
		if !strings.HasSuffix(path, ".socket") && !strings.HasSuffix(path, ".service") {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// verify checks existence, not execution; installation is not required.
		for _, command := range []string{"/usr/local/libexec/caddy-systemd-example/hello", "/usr/local/libexec/caddy-systemd-example/static", "/usr/local/libexec/caddy-systemd-example/stateful", "/usr/local/libexec/caddy-systemd-example/caddy-systemd-proxy", "/usr/sbin/nginx"} {
			content = bytes.ReplaceAll(content, []byte(command), []byte(executable))
		}
		target := filepath.Join(dir, filepath.Base(path))
		if err := os.WriteFile(target, content, 0600); err != nil {
			t.Fatal(err)
		}
		units = append(units, target)
	}
	cmd := exec.Command(analyze, append([]string{"verify", "--man=no"}, units...)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("systemd unit validation failed: %v\n%s", err, output)
	}
}

func TestExampleProxyBusIdentity(t *testing.T) {
	service, err := os.ReadFile("examples/systemd/caddy-example-proxy.service")
	if err != nil {
		t.Fatal(err)
	}

	users, err := os.ReadFile("examples/systemd/caddy-example.conf")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"User=caddy-example-proxy", "DynamicUser=yes", "SupplementaryGroups=caddy-example"} {
		if !bytes.Contains(service, []byte("\n"+line+"\n")) {
			t.Errorf("proxy service is missing %q", line)
		}
	}
	for _, line := range []string{"u caddy-example-proxy ", "g caddy-example "} {
		if !bytes.Contains(users, []byte("\n"+line)) {
			t.Errorf("sysusers config is missing %q", line)
		}
	}
	sysusers, err := exec.LookPath("systemd-sysusers")
	if err != nil {
		t.Skip("systemd-sysusers is needed to validate provisioning")
	}
	root := t.TempDir()
	path, err := filepath.Abs("examples/systemd/caddy-example.conf")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sysusers, "--root="+root, "--dry-run", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sysusers configuration failed validation: %v\n%s", err, output)
	}
}

func TestExampleProxyDoesNotDependOnBackends(t *testing.T) {
	proxy, err := os.ReadFile("examples/systemd/caddy-example-proxy.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(proxy), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && strings.Contains(line, "caddy-example-") && !strings.Contains(line, "caddy-example-proxy") &&
			(strings.Contains(line, ".socket") || strings.Contains(line, ".service")) {
			t.Errorf("proxy unit references a backend: %s", line)
		}
	}
	paths, err := filepath.Glob("examples/systemd/*.socket")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find socket units: %v", err)
	}
	frontends, err := filepath.Glob("examples/systemd/frontend/*/*.socket")
	if err != nil {
		t.Fatal(err)
	}
	paths = append(append(paths, "examples/systemd/frontend/caddy-example-proxy.socket"), frontends...)
	for _, path := range paths {
		unit, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(unit, []byte("\nWantedBy=sockets.target\n")) {
			t.Errorf("%s cannot be independently enabled", path)
		}
	}
}

func TestExampleFrontendSockets(t *testing.T) {
	for path, want := range map[string][]string{
		"examples/systemd/frontend/caddy-example-proxy.socket":                       {"ListenStream=127.0.0.1:1234", "FileDescriptorName=http"},
		"examples/systemd/frontend/https/caddy-example-proxy-https.socket":           {"ListenStream=443", "FileDescriptorName=https", "Service=caddy-example-proxy.service"},
		"examples/systemd/frontend/https/caddy-example-proxy-http3.socket":           {"ListenDatagram=443", "FileDescriptorName=http3", "Service=caddy-example-proxy.service"},
		"examples/systemd/frontend/https/caddy-example-proxy.socket.d/10-https.conf": {"ListenStream=\nListenStream=80"},
	} {
		unit, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range want {
			if !bytes.Contains(unit, []byte("\n"+line+"\n")) {
				t.Errorf("%s lacks %q", path, line)
			}
		}
	}
	proxy, err := os.ReadFile("examples/systemd/caddy-example-proxy.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Requires=caddy-example-proxy.socket", "SocketBindDeny=any", "CapabilityBoundingSet="} {
		if !bytes.Contains(proxy, []byte("\n"+line+"\n")) {
			t.Errorf("proxy service lacks %q", line)
		}
	}
}
