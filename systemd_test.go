package caddysystemdproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"go.uber.org/zap"
)

type fakeManager struct {
	mu    sync.Mutex
	units []unitStatus
}

func (m *fakeManager) Subscribe() *dbus.Error { return nil }

func (m *fakeManager) ListUnits() ([]unitStatus, *dbus.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]unitStatus(nil), m.units...), nil
}

func (m *fakeManager) setUnits(units ...unitStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.units = units
}

type fakeProperties struct {
	mu     sync.Mutex
	values map[string]map[string]dbus.Variant
}

func (p *fakeProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := make(map[string]dbus.Variant)
	for k, v := range p.values[iface] {
		result[k] = v
	}
	return result, nil
}

func testBus(t *testing.T) (*dbus.Conn, *fakeManager) {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon is needed for isolated D-Bus integration tests")
	}
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatal("D-Bus daemon did not report an address")
	}
	address := scanner.Text()
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", address)
	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if reply, err := conn.RequestName(systemdName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("claiming systemd bus name: %v, %v", reply, err)
	}
	manager := new(fakeManager)
	if err := conn.Export(manager, managerPath, managerAPI); err != nil {
		t.Fatal(err)
	}
	return conn, manager
}

func exportSocket(t *testing.T, conn *dbus.Conn, name, state, contents string, listeners []listener) (unitStatus, string) {
	t.Helper()
	fragment := filepath.Join(t.TempDir(), name)
	writeTestFile(t, fragment, contents)
	path := dbus.ObjectPath(string(managerPath) + "/unit/" + name[:len(name)-len(".socket")] + "_2esocket")
	props := &fakeProperties{values: map[string]map[string]dbus.Variant{
		unitAPI: {
			"FragmentPath": dbus.MakeVariant(fragment),
			"DropInPaths":  dbus.MakeVariant([]string{}),
		},
		socketAPI: {"Listen": dbus.MakeVariant(listeners)},
	}}
	if err := conn.Export(props, path, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}
	return unitStatus{Name: name, LoadState: "loaded", ActiveState: state, Path: path, JobPath: "/"}, fragment
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotActiveSocketsAndDropIns(t *testing.T) {
	conn, manager := testBus(t)
	active, _ := exportSocket(t, conn, "foo.socket", "active", "[X-Caddy]\nFQDN=old.example.com\n", []listener{
		{"Stream", "0.0.0.0:9999"}, {"Stream", "/run/foo.sock"},
		{"Stream", "0.0.0.0:9999"}, {"Datagram", "127.0.0.1:8888"},
	})
	dropIn := filepath.Join(t.TempDir(), "10-caddy.conf")
	writeTestFile(t, dropIn, "[X-Caddy]\nFQDN=\nFQDN=foo.example.com\n")
	props := &fakeProperties{values: map[string]map[string]dbus.Variant{
		unitAPI: {
			"FragmentPath": dbus.MakeVariant(filepath.Join(filepath.Dir(dropIn), "missing")),
			"DropInPaths":  dbus.MakeVariant([]string{dropIn}),
		},
		socketAPI: {"Listen": dbus.MakeVariant([]listener{{"Stream", "/run/dropin.sock"}})},
	}}
	fragment := filepath.Join(t.TempDir(), "foo.socket")
	writeTestFile(t, fragment, "[X-Caddy]\nFQDN=old.example.com\n")
	props.values[unitAPI]["FragmentPath"] = dbus.MakeVariant(fragment)
	if err := conn.Export(props, active.Path, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}
	inactive, _ := exportSocket(t, conn, "inactive.socket", "inactive", "[X-Caddy]\nFQDN=inactive.example.com\n", []listener{{"Stream", "9999"}})
	plain, _ := exportSocket(t, conn, "plain.socket", "active", "[Socket]\nListenStream=8080\n", []listener{{"Stream", "8080"}})
	manager.setUnits(inactive, plain, active)
	source, err := connectSystemd(context.Background(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer source.close()
	services, err := snapshotWithTimeout(context.Background(), source)
	if err != nil || len(services) != 1 {
		t.Fatalf("snapshot: %#v, %v", services, err)
	}
	if !reflect.DeepEqual(services[0].Config.Domains, []string{"foo.example.com"}) ||
		!reflect.DeepEqual(services[0].Upstreams, []string{"unix//run/dropin.sock"}) {
		t.Fatalf("wrong effective config: %#v", services[0])
	}
	props.mu.Lock()
	props.values[socketAPI]["Listen"] = dbus.MakeVariant([]listener{
		{"Stream", "0.0.0.0:9999"}, {"Stream", "/run/foo.sock"},
		{"Stream", "0.0.0.0:9999"}, {"Datagram", "127.0.0.1:8888"},
	})
	props.mu.Unlock()
	services, err = snapshotWithTimeout(context.Background(), source)
	if err != nil || len(services) != 1 || !reflect.DeepEqual(services[0].Upstreams, []string{"127.0.0.1:9999", "unix//run/foo.sock"}) {
		t.Fatalf("listener filtering: %#v, %v", services, err)
	}
	if err := os.Remove(fragment); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotWithTimeout(context.Background(), source); err == nil {
		t.Fatal("unreadable fragment must fail snapshot instead of deleting existing routes")
	}
}

func TestRelevantSignals(t *testing.T) {
	for _, tc := range []struct {
		signal *dbus.Signal
		want   bool
	}{
		{nil, false},
		{&dbus.Signal{Name: managerAPI + ".UnitNew", Body: []any{"foo.socket", dbus.ObjectPath("/")}}, true},
		{&dbus.Signal{Name: managerAPI + ".UnitNew", Body: []any{"foo.service"}}, false},
		{&dbus.Signal{Name: managerAPI + ".UnitRemoved", Body: []any{"foo.socket"}}, true},
		{&dbus.Signal{Name: managerAPI + ".Reloading", Body: []any{true}}, false},
		{&dbus.Signal{Name: managerAPI + ".Reloading", Body: []any{false}}, true},
		{&dbus.Signal{Name: "org.freedesktop.DBus.Properties.PropertiesChanged", Path: "/org/freedesktop/systemd1/unit/foo_2esocket", Body: []any{unitAPI}}, true},
		{&dbus.Signal{Name: "org.freedesktop.DBus.Properties.PropertiesChanged", Body: []any{socketAPI}}, true},
		{&dbus.Signal{Name: "org.freedesktop.DBus.Properties.PropertiesChanged", Path: "/org/freedesktop/systemd1/unit/foo_2eservice", Body: []any{unitAPI}}, false},
	} {
		if got := relevantSignal(tc.signal); got != tc.want {
			t.Errorf("signal %#v: got %v, want %v", tc.signal, got, tc.want)
		}
	}
}

func TestHostSystemdDiscovery(t *testing.T) {
	if os.Getenv("CADDY_SYSTEMD_PROXY_TEST_HOST_BUS") != "1" {
		t.Skip("set CADDY_SYSTEMD_PROXY_TEST_HOST_BUS=1 to query the real system bus")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	source, err := connectSystemd(ctx, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer source.close()
	services, err := source.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("discovered %d opted-in active sockets (read-only; no Caddy configuration loaded)", len(services))
}

func proxyTestBase(t *testing.T) (string, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	path := filepath.Join(t.TempDir(), "Caddyfile")
	writeTestFile(t, path, fmt.Sprintf("{\nadmin off\npersist_config off\nstorage file_system {\nroot %s\n}\nhttp_port %d\n}\nhttp://static.example.com {\nrespond \"static\"\n}\n", t.TempDir(), port))
	return path, fmt.Sprintf("http://127.0.0.1:%d/", port)
}

func startTestProxy(t *testing.T, base string, interval time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runProxy(ctx, base, interval) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("proxy stopped with error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("proxy failed to stop")
		}
	})
}

func waitResponse(t *testing.T, url, host, want string) {
	t.Helper()
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(5 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if readErr == nil {
				got = string(body)
				if got == want {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: got %q, want %q", host, got, want)
}

func TestProxyRoutesFollowDBusEvents(t *testing.T) {
	conn, manager := testBus(t)
	tcpBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tcp:"+r.Host)
	}))
	defer tcpBackend.Close()
	unixPath := filepath.Join(t.TempDir(), "backend.sock")
	ln, err := net.Listen("unix", unixPath)
	if err != nil {
		t.Fatal(err)
	}
	unixBackend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "unix") })}
	go unixBackend.Serve(ln)
	t.Cleanup(func() { unixBackend.Close() })
	tcp, _ := exportSocket(t, conn, "tcp.socket", "active", "[X-Caddy]\nFQDN=tcp.example.com alias.example.com\nTLS=off\n", []listener{{"Stream", tcpBackend.Listener.Addr().String()}})
	unix, unixFile := exportSocket(t, conn, "unix.socket", "inactive", "[X-Caddy]\nFQDN=unix.example.com\nTLS=off\n", []listener{{"Stream", unixPath}})
	manager.setUnits(tcp, unix)
	base, url := proxyTestBase(t)
	startTestProxy(t, base, time.Hour)
	waitResponse(t, url, "tcp.example.com", "tcp:tcp.example.com")
	waitResponse(t, url, "alias.example.com", "tcp:alias.example.com")
	waitResponse(t, url, "static.example.com", "static")
	unix.ActiveState = "active"
	manager.setUnits(tcp, unix)
	if err := conn.Emit(unix.Path, "org.freedesktop.DBus.Properties.PropertiesChanged", unitAPI, map[string]dbus.Variant{"ActiveState": dbus.MakeVariant("active")}, []string{}); err != nil {
		t.Fatal(err)
	}
	waitResponse(t, url, "unix.example.com", "unix")
	tcp.ActiveState = "inactive"
	manager.setUnits(tcp, unix)
	if err := conn.Emit(tcp.Path, "org.freedesktop.DBus.Properties.PropertiesChanged", unitAPI, map[string]dbus.Variant{"ActiveState": dbus.MakeVariant("inactive")}, []string{}); err != nil {
		t.Fatal(err)
	}
	waitResponse(t, url, "tcp.example.com", "")
	writeTestFile(t, unixFile, "[X-Caddy]\nFQDN=renamed.example.com\nTLS=off\n")
	if err := conn.Emit(managerPath, managerAPI+".Reloading", false); err != nil {
		t.Fatal(err)
	}
	waitResponse(t, url, "renamed.example.com", "unix")
	waitResponse(t, url, "unix.example.com", "")
	manager.setUnits()
	if err := conn.Emit(managerPath, managerAPI+".UnitRemoved", unix.Name, unix.Path); err != nil {
		t.Fatal(err)
	}
	waitResponse(t, url, "renamed.example.com", "")
	waitResponse(t, url, "static.example.com", "static")
}

func TestProxyPollingAndFailedReload(t *testing.T) {
	conn, manager := testBus(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "backend") }))
	defer backend.Close()
	socket, fragment := exportSocket(t, conn, "poll.socket", "active", "[X-Caddy]\nFQDN=before.example.com\nTLS=off\n", []listener{{"Stream", backend.Listener.Addr().String()}})
	manager.setUnits(socket)
	base, url := proxyTestBase(t)
	startTestProxy(t, base, 100*time.Millisecond)
	waitResponse(t, url, "before.example.com", "backend")
	writeTestFile(t, fragment, "[X-Caddy]\nFQDN=after.example.com\nTLS=off\n")
	waitResponse(t, url, "after.example.com", "backend")
	waitResponse(t, url, "before.example.com", "")
	original, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, base, "invalid {{{\n")
	time.Sleep(250 * time.Millisecond)
	waitResponse(t, url, "after.example.com", "backend")
	writeTestFile(t, base, string(original))
	writeTestFile(t, fragment, "[X-Caddy]\nFQDN=recovered.example.com\nTLS=off\n")
	waitResponse(t, url, "recovered.example.com", "backend")
}
