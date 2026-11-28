package caddysystemdproxy

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

func TestExampleHTTPSConfigurationAndRedirect(t *testing.T) {
	template, err := os.ReadFile("examples/Caddyfile.https")
	if err != nil {
		t.Fatal(err)
	}
	var services []socketService
	for _, unit := range []struct {
		name, host, upstream string
	}{
		{"caddy-example-go-unix.socket", "go-unix.example.com", "unix//run/caddy-example-go.sock"},
		{"caddy-example-go-tcp.socket", "go-tcp.example.com", "127.0.0.1:9123"},
		{"caddy-example-nginx.socket", "nginx.example.com", "unix//run/caddy-example-nginx.sock"},
		{"caddy-example-static.socket", "static.example.com", "unix//run/caddy-example-static.sock"},
		{"caddy-example-stateful.socket", "stateful.example.com", "unix//run/caddy-example-stateful.sock"},
	} {
		cfg, err := readServiceConfig([]string{filepath.Join("examples/systemd", unit.name)})
		if err != nil {
			t.Fatal(err)
		}
		if err := parseServiceConfig(strings.NewReader("[X-Caddy]\nFQDN=\nFQDN="+unit.host+"\nTLS=\n"), &cfg); err != nil {
			t.Fatal(err)
		}
		if err := cfg.validate(); err != nil || len(cfg.Domains) != 1 || cfg.Domains[0] != unit.host || cfg.TLS != "" {
			t.Fatalf("public override for %s: %#v, %v", unit.name, cfg, err)
		}
		services = append(services, socketService{Name: unit.name, Config: cfg, Upstreams: []string{unit.upstream}})
	}
	// fd numbers are placeholders here; the proxy reads them from systemd.
	listeners := frontendListeners{HTTP: []int{3}, HTTPS: []int{4}, HTTP3: []int{5}}
	generated, err := generateListenerConfig(template, "examples/Caddyfile.https", services, listeners)
	if err != nil {
		t.Fatal(err)
	}
	config := string(generated)
	for _, want := range []string{`"fd/3"`, `"fd/4"`, `"fdgram/5"`, `"disable_redirects":true`, `"go-unix.example.com"`, `"go-tcp.example.com"`, `"nginx.example.com"`, `"static.example.com"`, `"stateful.example.com"`} {
		if !strings.Contains(config, want) {
			t.Fatalf("HTTPS config lacks %s: %s", want, config)
		}
	}
	if strings.Contains(config, `"automatic_https":{"disable":true}`) || strings.Contains(config, `":443"`) || strings.Contains(config, `":80"`) || strings.Contains(config, ".localhost") {
		t.Fatalf("HTTP-only or port settings leaked into HTTPS config: %s", config)
	}

	// Serve the template over real inherited descriptors with a temporary CA;
	// public ACME and host trust stores must not be touched by this test.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "HTTPS example backend")
	}))
	defer backend.Close()
	httpFD, httpAddress := descriptorListener(t)
	httpsFD, httpsAddress := descriptorListener(t)
	listeners = frontendListeners{HTTP: []int{httpFD}, HTTPS: []int{httpsFD}}
	options := fmt.Sprintf("\n\tskip_install_trust\n\tstorage file_system {\n\t\troot %s\n\t}\n}\n", t.TempDir())
	base := strings.Replace(string(template), "\n}", options, 1)
	service := socketService{Name: "https.socket", Config: serviceConfig{Domains: []string{"example.test"}, TLS: "internal"},
		Upstreams: []string{backend.Listener.Addr().String()}}
	generated, err = generateListenerConfig([]byte(base), "Caddyfile", []socketService{service}, listeners)
	if err != nil {
		t.Fatal(err)
	}
	if err := caddy.Load(generated, true); err != nil {
		t.Fatal(err)
	}
	defer caddy.Stop()

	plain := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	secure := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "example.test", InsecureSkipVerify: true}, // Test-only local CA.
	}}
	defer secure.CloseIdleConnections()
	expectResponse(t, plain, "http://"+httpAddress+"/test", "example.test", func(resp *http.Response, _ string) bool {
		return resp.StatusCode == http.StatusMovedPermanently && resp.Header.Get("Location") == "https://example.test/test"
	})
	expectResponse(t, secure, "https://"+httpsAddress+"/", "example.test", func(resp *http.Response, body string) bool {
		return resp.StatusCode == http.StatusOK && body == "HTTPS example backend"
	})
}
