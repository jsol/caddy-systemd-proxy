package main

import (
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
	if os.Getenv("CADDY_STATIC_TEST_HELPER") != "1" {
		return
	}
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	main()
	os.Exit(0)
}

func TestInheritedSocketServesWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("working directory index"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "hello.txt"), []byte("static content"), 0644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "static.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	file, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestActivationProcess$")
	cmd.Dir = dir
	cmd.ExtraFiles = []*os.File{file}
	cmd.Env = append(os.Environ(), "CADDY_STATIC_TEST_HELPER=1", "LISTEN_FDS=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server exited: %v", err)
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("server did not stop gracefully")
		}
	})
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	request := func(method, path string) (int, string, string, error) {
		req, err := http.NewRequest(method, "http://example.localhost"+path, nil)
		if err != nil {
			return 0, "", "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header.Get("Allow"), err
	}
	var lastErr error
	ready := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		status, body, _, err := request("GET", "/")
		if err == nil && status == http.StatusOK && body == "working directory index" {
			ready = true
			break
		}
		lastErr = fmt.Errorf("status %d, body %q, error %v", status, body, err)
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("server not ready: %v", lastErr)
	}
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/assets/hello.txt", "static content", http.StatusOK},
		{"HEAD", "/assets/hello.txt", "", http.StatusOK},
		{"GET", "/missing", "", http.StatusNotFound},
		{"POST", "/", "", http.StatusMethodNotAllowed},
		{"GET", "/escape", "", 0},
	} {
		status, body, allow, err := request(tc.method, tc.path)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		if tc.path == "/escape" {
			if status == http.StatusOK || strings.Contains(body, "outside secret") {
				t.Fatalf("served symlink outside working directory: status %d, body %q", status, body)
			}
			continue
		}
		if status != tc.status || tc.body != "" && body != tc.body {
			t.Errorf("%s %s: status %d, body %q", tc.method, tc.path, status, body)
		}
		if tc.method == "POST" && allow != "GET, HEAD" {
			t.Errorf("unexpected Allow header %q", allow)
		}
	}
}

func TestRejectsMissingSocketActivation(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	for _, fds := range []string{"", "0", "2"} {
		t.Setenv("LISTEN_FDS", fds)
		if listener, err := activatedListener(); err == nil {
			listener.Close()
			t.Fatalf("accepted LISTEN_FDS=%q", fds)
		}
	}
	t.Setenv("LISTEN_PID", "0")
	t.Setenv("LISTEN_FDS", "1")
	if listener, err := activatedListener(); err == nil {
		listener.Close()
		t.Fatal("accepted incorrect LISTEN_PID")
	}
}
