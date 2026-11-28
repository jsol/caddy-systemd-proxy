package caddysystemdproxy

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/godbus/dbus/v5"
	"go.uber.org/zap"
)

func init() {
	caddy.RegisterModule(SystemdProxy{})
	flags := flag.NewFlagSet("systemd-proxy", flag.ContinueOnError)
	flags.String("caddyfile", "", "Base Caddyfile to extend with discovered sites")
	flags.Duration("polling-interval", 30*time.Second, "Full rescan interval (also detects file edits and retries failures)")
	caddycmd.RegisterCommand(caddycmd.Command{
		Name: "systemd-proxy", Short: "Run Caddy with routes discovered from systemd sockets",
		Usage: "[--caddyfile <path>] [--polling-interval <duration>]",
		Flags: flags, Func: runCommand,
	})
}

// SystemdProxy identifies the plugin in `caddy list-modules`.
// Discovery runs outside Caddy's app lifecycle so config reloads do not restart it.
type SystemdProxy struct{}

func (SystemdProxy) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "systemd_proxy", New: func() caddy.Module { return new(SystemdProxy) }}
}

func runCommand(flags caddycmd.Flags) (int, error) {
	interval := flags.Duration("polling-interval")
	if interval <= 0 {
		return 1, fmt.Errorf("polling-interval must be positive")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := runProxy(ctx, flags.String("caddyfile"), interval); err != nil {
		return 1, err
	}
	return 0, nil
}

func runProxy(ctx context.Context, filename string, interval time.Duration) error {
	log := caddy.Log().Named("systemd-proxy")
	listeners, err := systemdListeners()
	if err != nil {
		return fmt.Errorf("reading systemd frontend listeners: %w", err)
	}
	if listeners.active() {
		log.Info("using systemd frontend listeners",
			zap.Ints("http", listeners.HTTP), zap.Ints("https", listeners.HTTPS), zap.Ints("http3", listeners.HTTP3))
	}
	source, err := connectSystemd(ctx, log)
	if err != nil {
		return fmt.Errorf("connecting to systemd system bus: %w", err)
	}
	defer func() {
		if source != nil {
			source.close()
		}
	}()
	var lastConfig []byte
	refresh := func() error {
		services, err := snapshotWithTimeout(ctx, source)
		if err != nil {
			return err
		}
		var base []byte
		if filename != "" {
			base, err = os.ReadFile(filename)
			if err != nil {
				return err
			}
		}
		services = usableServices(log, services, listeners)
		cfg, err := generateListenerConfig(base, filename, services, listeners)
		if err != nil {
			return err
		}
		if bytes.Equal(cfg, lastConfig) {
			return nil
		}
		if err := caddy.Load(cfg, false); err != nil {
			return err
		}
		lastConfig = cfg
		log.Info("updated systemd routes", zap.Int("sockets", len(services)))
		return nil
	}
	if err := refresh(); err != nil {
		return fmt.Errorf("initial configuration: %w", err)
	}
	defer func() {
		if err := caddy.Stop(); err != nil {
			log.Error("stopping Caddy", zap.Error(err))
		}
	}()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	debounce := time.NewTimer(time.Hour)
	if !debounce.Stop() {
		<-debounce.C
	}
	defer debounce.Stop()
	var debounceC <-chan time.Time
	for {
		var signals <-chan *dbus.Signal
		var disconnected <-chan struct{}
		if source != nil {
			signals = source.signals
			disconnected = source.conn.Context().Done()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-disconnected:
			log.Warn("system bus disconnected; retaining routes until reconnection")
			source.close()
			source = nil
		case event := <-signals:
			if relevantSignal(event) && debounceC == nil {
				debounce.Reset(100 * time.Millisecond)
				debounceC = debounce.C
			}
		case <-debounceC:
			debounceC = nil
			if source != nil {
				if err := refresh(); err != nil {
					log.Error("refresh failed; retaining last valid configuration", zap.Error(err))
				}
			}
		case <-ticker.C:
			if source == nil {
				source, err = connectSystemd(ctx, log)
				if err != nil {
					log.Error("reconnecting to systemd", zap.Error(err))
					continue
				}
			}
			if err := refresh(); err != nil {
				log.Error("refresh failed; retaining last valid configuration", zap.Error(err))
			}
		}
	}
}

// usableServices skips sites whose HTTP mode has no inherited listener, so one
// mismatched backend does not prevent every other route from loading.
func usableServices(log *zap.Logger, services []socketService, listeners frontendListeners) []socketService {
	usable := services[:0:0]
	for _, service := range services {
		if err := listeners.supports(service.Config); err != nil && len(service.Config.Domains) > 0 {
			log.Warn("skipping systemd socket", zap.String("unit", service.Name), zap.Error(err))
			continue
		}
		usable = append(usable, service)
	}
	return usable
}
