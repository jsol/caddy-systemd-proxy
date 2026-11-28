package caddysystemdproxy

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2/caddyconfig"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	_ "github.com/caddyserver/caddy/v2/modules/standard"
)

func generateConfig(base []byte, filename string, services []socketService) ([]byte, error) {
	return generateListenerConfig(base, filename, services, frontendListeners{})
}

func generateListenerConfig(base []byte, filename string, services []socketService, listeners frontendListeners) ([]byte, error) {
	var out strings.Builder
	out.Write(base)
	out.WriteString("\n")
	services = append([]socketService(nil), services...)
	sort.Slice(services, func(i, j int) bool { return services[i].Name < services[j].Name })
	owners := make(map[string]string)
	for _, service := range services {
		cfg := service.Config
		if err := cfg.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", service.Name, err)
		}
		if len(cfg.Domains) == 0 || len(service.Upstreams) == 0 {
			continue
		}
		var sites []string
		for _, domain := range cfg.Domains {
			if owner, ok := owners[domain]; ok {
				return nil, fmt.Errorf("FQDN %s is claimed by both %s and %s", domain, owner, service.Name)
			}
			owners[domain] = service.Name
			if cfg.TLS == "off" {
				domain = "http://" + domain
			}
			sites = append(sites, domain)
		}
		out.WriteString(strings.Join(sites, ", ") + " {\n")
		if err := listeners.supports(cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", service.Name, err)
		}
		if cfg.TLS == "off" {
			if len(listeners.HTTP) > 0 {
				out.WriteString(bindDirective("fd", listeners.HTTP, "h1"))
			}
		} else if len(listeners.HTTPS) > 0 {
			out.WriteString(bindDirective("fd", listeners.HTTPS, "h1 h2"))
			if len(listeners.HTTP3) > 0 {
				out.WriteString(bindDirective("fdgram", listeners.HTTP3, "h3"))
			}
		}
		if cfg.TLS == "internal" {
			out.WriteString("\ttls internal\n")
		}
		out.WriteString("\treverse_proxy")
		for _, address := range service.Upstreams {
			out.WriteString(" " + strconv.Quote(address))
		}
		if cfg.Scheme != "http" {
			out.WriteString(" {\n\t\ttransport http {\n")
			if cfg.Scheme == "https" {
				out.WriteString("\t\t\ttls\n")
				if cfg.TLSServerName != "" {
					out.WriteString("\t\t\ttls_server_name " + cfg.TLSServerName + "\n")
				}
			} else {
				out.WriteString("\t\t\tversions h2c 1.1\n")
			}
			out.WriteString("\t\t}\n\t}\n")
		} else {
			out.WriteString("\n")
		}
		out.WriteString("}\n")
	}
	if len(listeners.HTTP) > 0 && len(listeners.HTTPS) > 0 {
		// Replace Caddy's automatic redirect server, which would otherwise
		// try to bind the HTTP port itself.
		out.WriteString("http:// {\n")
		out.WriteString(bindDirective("fd", listeners.HTTP, "h1"))
		out.WriteString("\tredir https://{host}{uri} permanent\n}\n")
	}
	adapter := caddyconfig.GetAdapter("caddyfile")
	if adapter == nil {
		return nil, fmt.Errorf("Caddyfile adapter unavailable")
	}
	config, _, err := adapter.Adapt(caddyfile.Format([]byte(out.String())), map[string]any{"filename": filename})
	if err != nil || !listeners.active() {
		return config, err
	}
	return disableAutomaticRedirects(config)
}

// Automatic redirects bind the numeric HTTP port, which is owned by systemd
// when the proxy receives inherited listeners.
func disableAutomaticRedirects(config []byte) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal(config, &root); err != nil {
		return nil, err
	}
	apps, _ := root["apps"].(map[string]any)
	httpApp, _ := apps["http"].(map[string]any)
	servers, _ := httpApp["servers"].(map[string]any)
	for name, value := range servers {
		server, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if len(server) == 0 {
			// The adapter can leave an empty placeholder after grouping
			// datagram descriptor binds into their HTTPS server.
			delete(servers, name)
			continue
		}
		auto, _ := server["automatic_https"].(map[string]any)
		if auto == nil {
			auto = map[string]any{}
			server["automatic_https"] = auto
		}
		auto["disable_redirects"] = true
	}
	return json.Marshal(root)
}
