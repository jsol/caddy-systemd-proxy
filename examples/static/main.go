// This server serves files from its working directory over a systemd listener.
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
	"strconv"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// Anchor lookups to the service's WorkingDirectory. Root.FS prevents
	// symlinks from escaping that directory, unlike http.Dir.
	root, err := os.OpenRoot(".")
	if err != nil {
		return fmt.Errorf("opening working directory: %w", err)
	}
	defer root.Close()

	listener, err := activatedListener()
	if err != nil {
		return err
	}
	defer listener.Close()

	files := http.FileServerFS(root.FS())
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			files.ServeHTTP(w, r)
		}),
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
	log.Printf("serving working directory on inherited %s listener at %s", listener.Addr().Network(), listener.Addr())
	err = server.Serve(listener)
	cancel()
	<-stopped
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func activatedListener() (net.Listener, error) {
	// For Accept=no, systemd passes listening descriptors starting at fd 3.
	// LISTEN_PID prevents accidentally accepting metadata meant for a parent.
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	if err != nil || pid != os.Getpid() || os.Getenv("LISTEN_FDS") != "1" {
		return nil, fmt.Errorf("expected one systemd listener for this process (LISTEN_PID and LISTEN_FDS)")
	}
	file := os.NewFile(3, "systemd-listener")
	if file == nil {
		return nil, fmt.Errorf("systemd listener fd 3 is unavailable")
	}
	defer file.Close()
	// FileListener duplicates fd 3 and does not unlink an inherited Unix path.
	listener, err := net.FileListener(file)
	if err != nil {
		return nil, fmt.Errorf("adopting systemd listener: %w", err)
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(name)
	}
	return listener, nil
}
