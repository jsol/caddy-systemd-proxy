// This example demonstrates systemd's language-independent socket activation
// protocol: inherit a listening file descriptor, then serve HTTP on it.
// The same program handles TCP and Unix sockets without binding either itself.
package main

import (
	"context"
	"errors"
	"fmt"
	"html"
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
	// systemd has already called socket(), bind() and listen(), using the address
	// in the .socket unit's ListenStream=. With Accept=no (the default), our job
	// is to accept connections on that listener, not create a replacement.
	listener, err := activatedListener()
	if err != nil {
		return err
	}
	defer listener.Close()

	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<!doctype html><html><head><title>Hello from Go</title></head>"+
				"<body><h1>Hello from Go!</h1><p>systemd supplied a %s listener.</p></body></html>\n",
				html.EscapeString(listener.Addr().Network()))
		}),
	}
	// Socket activation changes how the listener is obtained, not HTTP handling
	// or service shutdown. SIGTERM is systemd's normal stop signal; SIGINT also
	// supports Ctrl+C when testing with systemd-socket-activate.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// Stop accepting new connections and let existing requests finish.
		// Force connections closed if the grace period expires.
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
	}()

	log.Printf("serving inherited %s listener at %s", listener.Addr().Network(), listener.Addr())

	// Serve runs HTTP's accept loop on the inherited socket. In another language,
	// pass the adopted socket to an HTTP server that accepts an existing listener.
	err = server.Serve(listener)

	// Serve returns when its listener closes, potentially before Shutdown has
	// finished draining requests. Wait for that work before the process exits.
	// Cancel also releases the shutdown goroutine if Serve failed independently.
	cancel()
	<-stopped
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func activatedListener() (net.Listener, error) {
	// LISTEN_PID identifies the process intended to consume the descriptors.
	// Check it to avoid accidentally using activation metadata inherited by a
	// child process. This is also why "go run" is not a suitable launcher here.
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	if err != nil || pid != os.Getpid() {
		return nil, fmt.Errorf("start via a systemd .socket unit: LISTEN_PID must identify this process")
	}
	// LISTEN_FDS is a count, not a descriptor number. The protocol places
	// listeners consecutively at fd 3, 4, ...; 0/1/2 remain stdin/stdout/stderr.
	// This example requires one listener. An implementation supporting several
	// would adopt each fd and could use LISTEN_FDNAMES to distinguish them.
	if os.Getenv("LISTEN_FDS") != "1" {
		return nil, fmt.Errorf("expected exactly one systemd listener (LISTEN_FDS=1)")
	}
	// Wrap fd 3 without opening a path or binding an address. The socket already
	// exists in the process's descriptor table, preserved across exec by systemd.
	file := os.NewFile(3, "systemd-listener")
	if file == nil {
		return nil, fmt.Errorf("systemd listener fd 3 is unavailable")
	}
	// Go's FileListener duplicates the descriptor and integrates it with Go's
	// network poller, so we can close the original wrapper after adoption.
	// In other languages, check whether the equivalent API duplicates the fd or
	// takes ownership of it; closing a transferred fd would break the listener.
	defer file.Close()
	listener, err := net.FileListener(file)
	if err != nil {
		return nil, fmt.Errorf("adopting systemd listener: %w", err)
	}
	// Consume the activation metadata so future child processes do not see it.
	// FileListener's duplicate is close-on-exec, preventing accidental fd leakage.
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(name)
	}
	// FileListener detects TCP versus Unix from the socket itself. For Unix, it
	// also leaves the socket pathname intact on close: systemd owns that path.
	// A port to another language must likewise avoid unlinking an inherited
	// socket; systemd keeps its own listener open for later service activations.
	return listener, nil
}
