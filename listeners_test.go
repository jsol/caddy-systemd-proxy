package caddysystemdproxy

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

func TestParseSystemdListeners(t *testing.T) {
	kinds := map[int]string{3: socketStream, 4: socketStream, 5: socketStream, 6: socketDatagram}
	inspect := func(fd int) (string, error) { return kinds[fd], nil }
	got, err := parseSystemdListeners(4, []string{"http", "https", "https", "http3"}, inspect)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got.HTTP, got.HTTPS, got.HTTP3) != "[3] [4 5] [6]" {
		t.Fatalf("unexpected listeners: %#v", got)
	}
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{"http", "https", "https"}, "name each"},
		{[]string{"caddy.socket", "https", "https", "http3"}, "unsupported FileDescriptorName"},
		{[]string{"http3", "https", "https", "http3"}, "must be a datagram"},
		{[]string{"http", "https", "https", "https"}, "must be a listening stream"},
	} {
		_, err := parseSystemdListeners(4, tc.names, inspect)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: got %v, want %q", tc.names, err, tc.want)
		}
	}
	kinds[3] = socketDatagram
	if _, err := parseSystemdListeners(1, []string{"http3"}, inspect); err == nil || !strings.Contains(err.Error(), "requires an https") {
		t.Fatalf("http3 without https: %v", err)
	}
}

func TestGenerateDescriptorBindsAndRedirect(t *testing.T) {
	listeners := frontendListeners{HTTP: []int{3}, HTTPS: []int{4, 5}, HTTP3: []int{6}}
	services := []socketService{
		{Name: "plain.socket", Config: serviceConfig{Domains: []string{"plain.test"}, TLS: "off"}, Upstreams: []string{"127.0.0.1:1"}},
		{Name: "secure.socket", Config: serviceConfig{Domains: []string{"secure.test"}}, Upstreams: []string{"127.0.0.1:2"}},
	}
	generated, err := generateListenerConfig(nil, "Caddyfile", services, listeners)
	if err != nil {
		t.Fatal(err)
	}
	config := string(generated)
	for _, want := range []string{`"fd/3"`, `"fd/4","fd/5"`, `"fdgram/6"`, `"listen_protocols":[["h1","h2"],["h1","h2"],["h3"]]`, `"disable_redirects":true`, `https://{http.request.host}{http.request.uri}`} {
		if !strings.Contains(config, want) {
			t.Fatalf("config lacks %s: %s", want, config)
		}
	}
	if strings.Contains(config, `{}`) {
		t.Fatalf("config contains an empty server: %s", config)
	}
	if strings.Contains(config, `":80"`) || strings.Contains(config, `":443"`) {
		t.Fatalf("config binds numeric ports: %s", config)
	}
	if _, err := generateListenerConfig(nil, "Caddyfile", services, frontendListeners{HTTPS: []int{4}}); err == nil {
		t.Fatal("TLS=off site accepted without an http listener")
	}
	usable := usableServices(caddy.Log(), services, frontendListeners{HTTPS: []int{4}})
	if len(usable) != 1 || usable[0].Name != "secure.socket" {
		t.Fatalf("unexpected usable services: %#v", usable)
	}
}

// Caddy keeps descriptor files it opens in a global cache; keep test listener
// files alive as well so their finalizers cannot close descriptors in use.
var testDescriptorFiles []*os.File

func descriptorListener(t *testing.T) (int, string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	file, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	ln.Close()
	testDescriptorFiles = append(testDescriptorFiles, file)
	return int(file.Fd()), address
}

func TestProxyServesDescriptorListeners(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "descriptor backend")
	}))
	defer backend.Close()
	httpFD, httpAddress := descriptorListener(t)
	httpsFD, httpsAddress := descriptorListener(t)
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udpFile, err := udp.(*net.UDPConn).File()
	if err != nil {
		t.Fatal(err)
	}
	udp.Close()
	testDescriptorFiles = append(testDescriptorFiles, udpFile)
	listeners := frontendListeners{HTTP: []int{httpFD}, HTTPS: []int{httpsFD}, HTTP3: []int{int(udpFile.Fd())}}
	base := fmt.Sprintf("{\n\tadmin off\n\tpersist_config off\n\tskip_install_trust\n\tstorage file_system {\n\t\troot %s\n\t}\n}\n", t.TempDir())
	services := []socketService{
		{Name: "plain.socket", Config: serviceConfig{Domains: []string{"plain.test"}, TLS: "off"}, Upstreams: []string{backend.Listener.Addr().String()}},
		{Name: "secure.socket", Config: serviceConfig{Domains: []string{"secure.test"}, TLS: "internal"}, Upstreams: []string{backend.Listener.Addr().String()}},
	}
	load := func(services []socketService) {
		t.Helper()
		config, err := generateListenerConfig([]byte(base), "Caddyfile", services, listeners)
		if err != nil {
			t.Fatal(err)
		}
		if err := caddy.Load(config, true); err != nil {
			t.Fatal(err)
		}
	}
	load(services)
	defer caddy.Stop()

	plain := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	secure := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "secure.test", InsecureSkipVerify: true}, // Test-only local CA.
	}}
	defer secure.CloseIdleConnections()
	expect := func(client *http.Client, url, host string, check func(*http.Response, string) bool) {
		t.Helper()
		expectResponse(t, client, url, host, check)
	}
	backendOK := func(resp *http.Response, body string) bool {
		return resp.StatusCode == http.StatusOK && body == "descriptor backend"
	}
	expect(plain, "http://"+httpAddress+"/", "plain.test", backendOK)
	expect(plain, "http://"+httpAddress+"/path", "secure.test", func(resp *http.Response, _ string) bool {
		return resp.StatusCode == http.StatusMovedPermanently && resp.Header.Get("Location") == "https://secure.test/path"
	})
	expect(secure, "https://"+httpsAddress+"/", "secure.test", backendOK)

	// Reloads must reopen listeners from the same inherited descriptors.
	load(services[1:])
	expect(plain, "http://"+httpAddress+"/", "plain.test", func(resp *http.Response, _ string) bool {
		return resp.StatusCode == http.StatusMovedPermanently
	})
	expect(secure, "https://"+httpsAddress+"/", "secure.test", backendOK)
}

func expectResponse(t *testing.T, client *http.Client, url, host string, check func(*http.Response, string) bool) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			last = err.Error()
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if check(resp, string(body)) {
			return
		}
		last = fmt.Sprintf("status %d, location %q, body %q", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	t.Fatalf("%s %s: %s", host, url, last)
}
