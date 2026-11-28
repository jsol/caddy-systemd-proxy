package caddysystemdproxy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"go.uber.org/zap"
)

const (
	systemdName = "org.freedesktop.systemd1"
	managerPath = dbus.ObjectPath("/org/freedesktop/systemd1")
	managerAPI  = systemdName + ".Manager"
	unitAPI     = systemdName + ".Unit"
	socketAPI   = systemdName + ".Socket"
)

type socketService struct {
	Name      string
	Config    serviceConfig
	Upstreams []string
}

type unitStatus struct {
	Name, Description, LoadState, ActiveState, SubState, Following string
	Path                                                           dbus.ObjectPath
	JobID                                                          uint32
	JobType                                                        string
	JobPath                                                        dbus.ObjectPath
}

type listener struct {
	Type, Address string
}

type systemdSource struct {
	conn    *dbus.Conn
	signals chan *dbus.Signal
	log     *zap.Logger
}

func connectSystemd(ctx context.Context, log *zap.Logger) (*systemdSource, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	s := &systemdSource{conn: conn, signals: make(chan *dbus.Signal, 256), log: log}
	conn.Signal(s.signals)
	// Subscribe before the initial snapshot so startup changes cannot be missed.
	for _, options := range [][]dbus.MatchOption{
		{dbus.WithMatchSender(systemdName), dbus.WithMatchInterface(managerAPI)},
		{dbus.WithMatchSender(systemdName), dbus.WithMatchInterface("org.freedesktop.DBus.Properties"), dbus.WithMatchPathNamespace(managerPath)},
	} {
		if err := conn.AddMatchSignalContext(ctx, options...); err != nil {
			s.close()
			return nil, err
		}
	}
	if err := conn.Object(systemdName, managerPath).CallWithContext(ctx, managerAPI+".Subscribe", 0).Err; err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *systemdSource) close() {
	s.conn.RemoveSignal(s.signals)
	s.conn.Close()
}

func (s *systemdSource) snapshot(ctx context.Context) ([]socketService, error) {
	var units []unitStatus
	if err := s.conn.Object(systemdName, managerPath).CallWithContext(ctx, managerAPI+".ListUnits", 0).Store(&units); err != nil {
		return nil, err
	}
	var services []socketService
	for _, u := range units {
		if !strings.HasSuffix(u.Name, ".socket") || u.LoadState != "loaded" || u.ActiveState != "active" {
			continue
		}
		props, err := s.properties(ctx, u.Path, unitAPI)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u.Name, err)
		}
		var fragment string
		var dropIns []string
		if err := storeProperty(props, "FragmentPath", &fragment); err != nil {
			return nil, err
		}
		if err := storeProperty(props, "DropInPaths", &dropIns); err != nil {
			return nil, err
		}
		cfg, err := readServiceConfig(append([]string{fragment}, dropIns...))
		if err != nil {
			var pathErr *os.PathError
			if errors.As(err, &pathErr) {
				return nil, fmt.Errorf("%s: %w", u.Name, err)
			}
			s.log.Warn("ignoring invalid socket configuration", zap.String("unit", u.Name), zap.Error(err))
			continue
		}
		if len(cfg.Domains) == 0 {
			continue
		}
		props, err = s.properties(ctx, u.Path, socketAPI)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u.Name, err)
		}
		var listeners []listener
		if err := storeProperty(props, "Listen", &listeners); err != nil {
			return nil, err
		}
		service := socketService{Name: u.Name, Config: cfg}
		seen := make(map[string]bool)
		for _, l := range listeners {
			if l.Type != "Stream" {
				continue
			}
			address, err := upstreamAddress(l.Address)
			if err != nil {
				s.log.Warn("ignoring unsupported listener", zap.String("unit", u.Name), zap.Error(err))
				continue
			}
			if !seen[address] {
				service.Upstreams = append(service.Upstreams, address)
				seen[address] = true
			}
		}
		if len(service.Upstreams) == 0 {
			s.log.Warn("socket has no supported ListenStream", zap.String("unit", u.Name))
			continue
		}
		sort.Strings(service.Upstreams)
		services = append(services, service)
	}
	sort.Slice(services, func(i, j int) bool { return services[i].Name < services[j].Name })
	return services, nil
}

func (s *systemdSource) properties(ctx context.Context, path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var props map[string]dbus.Variant
	err := s.conn.Object(systemdName, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, iface).Store(&props)
	return props, err
}

func storeProperty(props map[string]dbus.Variant, name string, dest any) error {
	v, ok := props[name]
	if !ok {
		return fmt.Errorf("systemd property %s missing", name)
	}
	return dbus.Store([]any{v.Value()}, dest)
}

func relevantSignal(signal *dbus.Signal) bool {
	if signal == nil {
		return false
	}
	switch signal.Name {
	case managerAPI + ".UnitNew", managerAPI + ".UnitRemoved":
		name, ok := firstString(signal.Body)
		return ok && strings.HasSuffix(name, ".socket")
	case managerAPI + ".Reloading":
		if len(signal.Body) != 1 {
			return false
		}
		reloading, ok := signal.Body[0].(bool)
		return ok && !reloading
	case "org.freedesktop.DBus.Properties.PropertiesChanged":
		iface, ok := firstString(signal.Body)
		return ok && (iface == socketAPI || iface == unitAPI && strings.HasSuffix(string(signal.Path), "_2esocket"))
	}
	return false
}

func firstString(body []any) (string, bool) {
	if len(body) == 0 {
		return "", false
	}
	v, ok := body[0].(string)
	return v, ok
}

func snapshotWithTimeout(ctx context.Context, s *systemdSource) ([]socketService, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.snapshot(ctx)
}
