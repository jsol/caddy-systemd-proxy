package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestActivationProcess(t *testing.T) {
	if os.Getenv("CADDY_EXAMPLE_ACTIVATION_HELPER") != "1" {
		return
	}
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	main()
	os.Exit(0)
}

func TestActivationEnvironment(t *testing.T) {
	for _, tc := range []struct{ pid, fds string }{
		{"", "1"}, {"invalid", "1"}, {"0", "1"},
		{strconv.Itoa(os.Getpid()), ""}, {strconv.Itoa(os.Getpid()), "2"},
	} {
		t.Setenv("LISTEN_PID", tc.pid)
		t.Setenv("LISTEN_FDS", tc.fds)
		if ln, err := activatedListener(); err == nil {
			ln.Close()
			t.Errorf("accepted LISTEN_PID=%q, LISTEN_FDS=%q", tc.pid, tc.fds)
		}
	}
}

func listenerFile(t *testing.T, network, address string) (net.Listener, *os.File) {
	t.Helper()
	ln, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f, err := ln.(interface{ File() (*os.File, error) }).File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return ln, f
}

func startChild(t *testing.T, cmd *exec.Cmd, stop os.Signal) (func(), *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	finish := func() {
		if stopped {
			return
		}
		stopped = true
		if err := cmd.Process.Signal(stop); err != nil && err != os.ErrProcessDone {
			t.Errorf("signaling child: %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("child failed: %v\n%s", err, logs.String())
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Errorf("child did not stop gracefully\n%s", logs.String())
		}
	}
	t.Cleanup(finish)
	return finish, &logs
}

func getPage(t *testing.T, network, address string) string {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 500 * time.Millisecond}
	var lastErr error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		resp, err := client.Get("http://example.localhost/")
		if err == nil {
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				return string(body)
			}
			err = fmt.Errorf("HTTP %s, read error %v", resp.Status, readErr)
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("backend did not serve a page: %v", lastErr)
	return ""
}

func TestInheritedGoListeners(t *testing.T) {
	for _, network := range []string{"unix", "tcp"} {
		t.Run(network, func(t *testing.T) {
			address := "127.0.0.1:0"
			if network == "unix" {
				address = filepath.Join(t.TempDir(), "hello.sock")
			}
			ln, f := listenerFile(t, network, address)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(executable, "-test.run=^TestActivationProcess$")
			cmd.ExtraFiles = []*os.File{f}
			cmd.Env = append(os.Environ(), "CADDY_EXAMPLE_ACTIVATION_HELPER=1", "LISTEN_FDS=1")
			finish, _ := startChild(t, cmd, syscall.SIGTERM)
			page := getPage(t, network, ln.Addr().String())
			if !strings.Contains(page, "Hello from Go!") || !strings.Contains(page, "a "+network+" listener") {
				t.Fatalf("wrong page: %s", page)
			}
			finish()
			if network == "unix" {
				if _, err := os.Stat(address); err != nil {
					t.Fatalf("backend removed systemd's Unix socket: %v", err)
				}
			}
		})
	}
}

func TestNginxInheritedUnixSocket(t *testing.T) {
	nginx, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx is needed for the inherited-socket integration test")
	}
	dir := t.TempDir()
	runtime := filepath.Join(dir, "runtime")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	ln, f := listenerFile(t, "unix", runtime+".sock")
	config, err := os.ReadFile("../nginx/nginx.conf")
	if err != nil {
		t.Fatal(err)
	}
	static, err := filepath.Abs("../nginx/html")
	if err != nil {
		t.Fatal(err)
	}
	config = bytes.ReplaceAll(config, []byte("/run/caddy-example-nginx"), []byte(runtime))
	config = bytes.ReplaceAll(config, []byte("/usr/local/share/caddy-systemd-example"), []byte(static))
	configPath := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nginx, "-e", "stderr", "-p", dir+"/", "-c", configPath)
	if os.Geteuid() == 0 {
		// Avoid root's default nobody worker being unable to traverse t.TempDir().
		cmd.Args = append(cmd.Args, "-g", "master_process off;")
	}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = append(os.Environ(), "NGINX=3;")
	finish, logs := startChild(t, cmd, syscall.SIGQUIT)
	page := getPage(t, "unix", ln.Addr().String())
	if !strings.Contains(page, "Hello from nginx!") {
		t.Fatalf("wrong static page: %s", page)
	}
	finish()
	if !strings.Contains(logs.String(), `using inherited sockets from "3;"`) {
		t.Fatalf("nginx did not confirm descriptor inheritance:\n%s", logs.String())
	}
	if _, err := os.Stat(ln.Addr().String()); err != nil {
		t.Fatalf("nginx removed systemd's Unix socket: %v", err)
	}
}
