// This socket-activated example stores a counter in systemd-managed state.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// StateDirectory= creates this directory and provides its absolute path.
	// Do not fall back to the current directory if the unit is misconfigured.
	dir := os.Getenv("STATE_DIRECTORY")
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("STATE_DIRECTORY must name an absolute state directory")
	}
	listener, err := activatedListener()
	if err != nil {
		return err
	}
	defer listener.Close()

	server := &http.Server{
		Handler:           &counter{dir: dir},
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
	}()
	log.Printf("serving inherited %s listener; state directory: %s", listener.Addr().Network(), dir)
	err = server.Serve(listener)
	cancel()
	<-stopped
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type counter struct {
	dir string
	mu  sync.Mutex
}

func (c *counter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/increment" {
		http.NotFound(w, r)
		return
	}
	if (r.URL.Path == "/" && r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		(r.URL.Path == "/increment" && r.Method != http.MethodPost) {
		if r.URL.Path == "/" {
			w.Header().Set("Allow", "GET, HEAD")
		} else {
			w.Header().Set("Allow", "POST")
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Serialize read-modify-write requests within this service process.
	c.mu.Lock()
	defer c.mu.Unlock()
	value, err := c.read()
	if err == nil && r.URL.Path == "/increment" {
		if value == ^uint64(0) {
			err = errors.New("counter overflow")
		} else {
			err = c.write(value + 1)
		}
	}
	if err != nil {
		log.Printf("counter state: %v", err)
		http.Error(w, "state unavailable", http.StatusInternalServerError)
		return
	}
	if r.URL.Path == "/increment" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!doctype html><html><head><title>Persistent counter</title></head>"+
		"<body><h1>Persistent counter: %d</h1>"+
		"<form method=\"post\" action=\"/increment\"><button>Increment</button></form></body></html>\n", value)
}

func (c *counter) read() (uint64, error) {
	data, err := os.ReadFile(filepath.Join(c.dir, "counter"))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

func (c *counter) write(value uint64) error {
	// Write and sync a temporary file in the same directory, then rename it:
	// readers see either the old value or the complete new value.
	file, err := os.CreateTemp(c.dir, ".counter-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = fmt.Fprintf(file, "%d\n", value); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(c.dir, "counter")); err != nil {
		return err
	}
	// Sync the directory as well so the rename is durable across a crash.
	dir, err := os.Open(c.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func activatedListener() (net.Listener, error) {
	// systemd passes the listening socket as fd 3 for this process.
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	if err != nil || pid != os.Getpid() || os.Getenv("LISTEN_FDS") != "1" {
		return nil, errors.New("expected one systemd listener for this process")
	}
	file := os.NewFile(3, "systemd-listener")
	if file == nil {
		return nil, errors.New("systemd listener fd 3 is unavailable")
	}
	defer file.Close()
	listener, err := net.FileListener(file)
	if err != nil {
		return nil, fmt.Errorf("adopting systemd listener: %w", err)
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(name)
	}
	return listener, nil
}
