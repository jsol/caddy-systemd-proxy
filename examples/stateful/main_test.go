package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestActivationProcess(t *testing.T) {
	if os.Getenv("CADDY_STATEFUL_TEST_HELPER") != "1" {
		return
	}
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	main()
	os.Exit(0)
}

func TestStateSurvivesProcessRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STATE_DIRECTORY", dir)
	socket := filepath.Join(t.TempDir(), "stateful.sock")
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
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	start := func() func() {
		cmd := exec.Command(executable, "-test.run=^TestActivationProcess$")
		cmd.ExtraFiles = []*os.File{file}
		cmd.Env = append(os.Environ(), "CADDY_STATEFUL_TEST_HELPER=1", "LISTEN_FDS=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			transport.CloseIdleConnections()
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
		}
		t.Cleanup(stop)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get("http://example.localhost/")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return stop
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("server did not become ready")
		return nil
	}
	stop := start()
	resp, err := client.Post("http://example.localhost/increment", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("increment status: %d", resp.StatusCode)
	}
	stop()
	start()
	resp, err = client.Get("http://example.localhost/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Persistent counter: 1") {
		t.Fatalf("state after restart: status %d, body %q, error %v", resp.StatusCode, body, err)
	}
}

func TestCounterConcurrentUpdatesAndErrors(t *testing.T) {
	dir := t.TempDir()
	handler := &counter{dir: dir}
	const updates = 20
	var wg sync.WaitGroup
	for i := 0; i < updates; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/increment", nil))
			if response.Code != http.StatusSeeOther {
				t.Errorf("increment status: %d", response.Code)
			}
		}()
	}
	wg.Wait()
	data, err := os.ReadFile(filepath.Join(dir, "counter"))
	if err != nil || string(data) != fmt.Sprintf("%d\n", updates) {
		t.Fatalf("counter: %q, %v", data, err)
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/increment", http.StatusMethodNotAllowed},
		{"POST", "/", http.StatusMethodNotAllowed},
		{"GET", "/missing", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
		if response.Code != tc.status {
			t.Errorf("%s %s: %d", tc.method, tc.path, response.Code)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "counter"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/increment", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("corrupt state: %d", response.Code)
	}
	data, err = os.ReadFile(filepath.Join(dir, "counter"))
	if err != nil || string(data) != "corrupt" {
		t.Fatalf("corrupt state was overwritten: %q, %v", data, err)
	}
	unavailable := &counter{dir: filepath.Join(dir, "missing")}
	response = httptest.NewRecorder()
	unavailable.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/increment", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("unwritable state: %d", response.Code)
	}
}
