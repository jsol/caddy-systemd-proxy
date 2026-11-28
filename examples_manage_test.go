package caddysystemdproxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runExampleManager(t *testing.T, action string, env ...string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	mock := `#!/bin/sh
name=${0##*/}
printf '%s' "$name" >>"$MOCK_LOG"
printf ' %s' "$@" >>"$MOCK_LOG"
printf '\n' >>"$MOCK_LOG"
case "$name" in
    id) if [ "${MOCK_NONROOT:-}" = 1 ]; then echo 1000; else echo 0; fi ;;
    sudo) [ "$1" = -- ] && shift; exec "$@" ;;
    systemctl)
        if [ "$1" = show ]; then
            if [ "${MOCK_MISSING:-}" = 1 ]; then echo not-found; else echo loaded; fi
        fi
        if [ "$1" = stop ] && [ "${MOCK_STOP_FAIL:-}" = 1 ]; then exit 1; fi ;;
    getent)
        if [ "${MOCK_NSS_FAIL:-}" = 1 ]; then exit 3; fi
        if [ "${MOCK_MISSING:-}" = 1 ] && [ -n "${2:-}" ]; then exit 2; fi
        case "$1:$2" in
            passwd:caddy-example-proxy) echo 'caddy-example-proxy:x:977:977::/:/usr/sbin/nologin' ;;
            passwd:)
                echo 'caddy-example-proxy:x:977:977::/:/usr/sbin/nologin'
                if [ "${MOCK_OTHER_PRIMARY:-}" = 1 ]; then echo 'other:x:999:978::/:/bin/false'; fi ;;
            group:caddy-example) echo "caddy-example:x:978:${MOCK_MEMBERS:-}" ;;
            group:caddy-example-proxy) echo 'caddy-example-proxy:x:977:' ;;
            *) exit 2 ;;
        esac ;;
    pgrep) [ "${MOCK_BUSY:-}" = 1 ] && exit 0 || exit 1 ;;
esac
`
	for _, name := range []string{"id", "sudo", "systemctl", "getent", "pgrep", "install", "systemd-sysusers", "go", "curl", "rm", "rmdir", "userdel", "groupdel"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(mock), 0755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "examples/manage.sh", action)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TMPDIR="+dir, "MOCK_LOG="+logPath)
	cmd.Env = append(cmd.Env, env...)
	output, err := cmd.CombinedOutput()
	log, readErr := os.ReadFile(logPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return string(output), string(log), err
}

func TestExampleManagerInstall(t *testing.T) {
	if _, err := os.Stat("/usr/sbin/nginx"); err != nil {
		t.Skip("the install command requires nginx at /usr/sbin/nginx")
	}
	output, log, err := runExampleManager(t, "install")
	if err != nil {
		t.Fatalf("install failed: %v\n%s\n%s", err, output, log)
	}
	for _, expected := range []string{
		"go build -o ", "systemd-sysusers /usr/lib/sysusers.d/caddy-example.conf",
		"systemctl enable --now caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket caddy-example-stateful.socket",
		"systemctl enable --now caddy-example-proxy.socket",
		"systemctl enable --now caddy-example-proxy.service",
		"frontend/caddy-example-proxy.socket",
		"go-unix.localhost:1234:127.0.0.1", "go-tcp.localhost:1234:127.0.0.1", "nginx.localhost:1234:127.0.0.1", "static.localhost:1234:127.0.0.1", "stateful.localhost:1234:127.0.0.1",
		"./examples/stateful", "caddy-example-stateful.socket", "caddy-example-stateful.service",
	} {
		if !strings.Contains(log, expected) {
			t.Errorf("missing install action %q:\n%s", expected, log)
		}
	}
	stop := strings.Index(log, "systemctl stop caddy-example-proxy.service")
	replace := strings.Index(log, "install -m 0755")
	if stop < 0 || replace < stop {
		t.Fatalf("existing proxy must stop before replacing its executable:\n%s", log)
	}
}

func TestExampleManagerRemove(t *testing.T) {
	output, log, err := runExampleManager(t, "remove")
	if err != nil {
		t.Fatalf("remove failed: %v\n%s\n%s", err, output, log)
	}
	for _, expected := range []string{
		"systemctl stop caddy-example-proxy.service",
		"systemctl stop caddy-example-go-unix.socket",
		"systemctl stop caddy-example-go-unix.service",
		"systemctl disable caddy-example-proxy.service",
		"/etc/systemd/system/caddy-example-proxy.service",
		"systemctl stop caddy-example-proxy.socket", "systemctl disable caddy-example-proxy.socket",
		"systemctl stop caddy-example-proxy-https.socket", "/etc/systemd/system/caddy-example-proxy-http3.socket",
		"rm -rf -- /var/lib/private/caddy-example-proxy /var/lib/caddy-example-proxy",
		"rm -rf -- /var/lib/private/caddy-example-stateful /var/lib/caddy-example-stateful",
		"systemctl stop caddy-example-stateful.socket", "systemctl stop caddy-example-stateful.service",
		"/usr/local/libexec/caddy-systemd-example/stateful",
		"userdel caddy-example-proxy", "groupdel caddy-example",
	} {
		if !strings.Contains(log, expected) {
			t.Errorf("missing removal action %q:\n%s", expected, log)
		}
	}
	socket := strings.Index(log, "systemctl stop caddy-example-go-unix.socket")
	service := strings.Index(log, "systemctl stop caddy-example-go-unix.service")
	remove := strings.Index(log, "rm -f -- /etc/systemd/system/")
	if socket < 0 || service < socket || remove < service {
		t.Fatalf("sockets and services must stop before removal:\n%s", log)
	}
}

func TestExampleManagerRefusesUnsafeRemoval(t *testing.T) {
	for _, env := range []string{"MOCK_BUSY=1", "MOCK_MEMBERS=alice", "MOCK_OTHER_PRIMARY=1", "MOCK_NSS_FAIL=1", "MOCK_STOP_FAIL=1"} {
		t.Run(env, func(t *testing.T) {
			output, log, err := runExampleManager(t, "remove", env)
			if err == nil {
				t.Fatalf("expected refusal:\n%s\n%s", output, log)
			}

			for _, action := range []string{"rm -", "userdel ", "groupdel ", "systemctl disable "} {
				if strings.Contains(log, action) {
					t.Errorf("unsafe action %q after refusal:\n%s", action, log)
				}
			}
		})
	}
}

func TestExampleManagerRemoveAlreadyAbsent(t *testing.T) {
	output, log, err := runExampleManager(t, "remove", "MOCK_MISSING=1")
	if err != nil {
		t.Fatalf("repeated removal failed: %v\n%s\n%s", err, output, log)
	}

	for _, action := range []string{"systemctl stop ", "systemctl disable ", "userdel ", "groupdel "} {
		if strings.Contains(log, action) {
			t.Errorf("unexpected action %q for absent units and accounts:\n%s", action, log)
		}
	}

}

func TestExampleManagerUsesSudo(t *testing.T) {
	output, log, err := runExampleManager(t, "remove", "MOCK_NONROOT=1")
	if err != nil {
		t.Fatalf("non-root removal failed: %v\n%s\n%s", err, output, log)
	}
	if !strings.Contains(log, "sudo -- systemctl stop caddy-example-proxy.service") ||
		!strings.Contains(log, "sudo -- userdel caddy-example-proxy") {
		t.Fatalf("system operations must use sudo:\n%s", log)
	}
}
