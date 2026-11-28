package caddysystemdproxy

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// frontendListeners are sockets passed to the proxy process by systemd.
// Caddy addresses inherited sockets by descriptor number, so the systemd
// FileDescriptorName= is translated into fd/N or fdgram/N bind addresses.
type frontendListeners struct {
	HTTP  []int
	HTTPS []int
	HTTP3 []int
}

const (
	socketStream   = "stream"
	socketDatagram = "datagram"
)

func (l frontendListeners) active() bool {
	return len(l.HTTP)+len(l.HTTPS)+len(l.HTTP3) > 0
}

// supports reports whether a generated site can use the inherited frontend.
// Without inherited listeners, Caddy binds its configured ports normally.
func (l frontendListeners) supports(cfg serviceConfig) error {
	if !l.active() {
		return nil
	}
	if cfg.TLS == "off" && len(l.HTTP) == 0 {
		return fmt.Errorf("TLS=off requires a systemd listener named http")
	}
	if cfg.TLS != "off" && len(l.HTTPS) == 0 {
		return fmt.Errorf("HTTPS requires a systemd listener named https")
	}
	return nil
}

// systemdListeners consumes systemd's socket-activation environment.
func systemdListeners() (frontendListeners, error) {
	pidValue, ok := os.LookupEnv("LISTEN_PID")
	if !ok {
		return frontendListeners{}, nil
	}
	pid, err := strconv.Atoi(pidValue)
	if err != nil || pid != os.Getpid() {
		// Activation metadata inherited from another process is not ours.
		return frontendListeners{}, nil
	}
	count, err := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	if err != nil || count < 0 {
		return frontendListeners{}, fmt.Errorf("invalid LISTEN_FDS %q", os.Getenv("LISTEN_FDS"))
	}
	var names []string
	if value := os.Getenv("LISTEN_FDNAMES"); value != "" {
		names = strings.Split(value, ":")
	}
	listeners, err := parseSystemdListeners(count, names, inspectSocket)
	if err == nil {
		for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
			os.Unsetenv(name)
		}
	}
	return listeners, err
}

func parseSystemdListeners(count int, names []string, inspect func(int) (string, error)) (frontendListeners, error) {
	var listeners frontendListeners
	if count == 0 {
		return listeners, nil
	}
	if len(names) != count {
		return listeners, fmt.Errorf("LISTEN_FDNAMES must name each of the %d systemd listeners", count)
	}
	for i, name := range names {
		fd := 3 + i
		kind, err := inspect(fd)
		if err != nil {
			return listeners, fmt.Errorf("systemd listener %d (%s): %w", fd, name, err)
		}
		switch name {
		case "http", "https":
			if kind != socketStream {
				return listeners, fmt.Errorf("systemd listener %d (%s) must be a listening stream socket", fd, name)
			}
			if name == "http" {
				listeners.HTTP = append(listeners.HTTP, fd)
			} else {
				listeners.HTTPS = append(listeners.HTTPS, fd)
			}
		case "http3":
			if kind != socketDatagram {
				return listeners, fmt.Errorf("systemd listener %d (%s) must be a datagram socket", fd, name)
			}
			listeners.HTTP3 = append(listeners.HTTP3, fd)
		default:
			return listeners, fmt.Errorf("systemd listener %d has unsupported FileDescriptorName %q; use http, https or http3", fd, name)
		}
	}
	if len(listeners.HTTP3) > 0 && len(listeners.HTTPS) == 0 {
		return listeners, fmt.Errorf("an http3 systemd listener requires an https listener")
	}
	return listeners, nil
}

func bindDirective(network string, fds []int, protocols string) string {
	var out strings.Builder
	out.WriteString("\tbind")
	for _, fd := range fds {
		out.WriteString(" " + network + "/" + strconv.Itoa(fd))
	}
	out.WriteString(" {\n\t\tprotocols " + protocols + "\n\t}\n")
	return out.String()
}
