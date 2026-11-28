package caddysystemdproxy

import (
	"reflect"
	"strings"
	"testing"
)

func TestServiceConfigDropIns(t *testing.T) {
	var cfg serviceConfig
	for _, file := range []string{
		"[Unit]\nDescription=ignored\n[Socket]\nListenStream=9999\n[X-Caddy]\nFQDN=old.example.com\nTLS=internal\n",
		"[X-Caddy]\nFQDN=\nFQDN=Foo.example.com \\\n# comment inside continuation\n example.com\nFQDN=foo.example.com admin.example.com\nUpstreamScheme=https\nTLSServerName=backend.example.com\nTLS=\n",
	} {
		if err := parseServiceConfig(strings.NewReader(file), &cfg); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	want := serviceConfig{
		Domains: []string{"foo.example.com", "example.com", "admin.example.com"},
		Scheme:  "https", TLSServerName: "backend.example.com",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %#v, want %#v", cfg, want)
	}
}

func TestInvalidServiceConfig(t *testing.T) {
	for _, value := range []string{
		"FQDN=https://foo.example.com", "FQDN=foo.example.com:8443",
		"FQDN=foo{bar}.example.com", "FQDN=-foo.example.com",
		"FQDN=127.0.0.1", "UpstreamScheme=ftp", "TLS=insecure",
		"TLSServerName=backend.example.com", "Unknown=value", "FQDN=foo.example.com \\",
	} {
		t.Run(value, func(t *testing.T) {
			var cfg serviceConfig
			err := parseServiceConfig(strings.NewReader("[X-Caddy]\n"+value+"\n"), &cfg)
			if err == nil {
				err = cfg.validate()
			}
			if err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestUpstreamAddress(t *testing.T) {
	for input, want := range map[string]string{
		"9999": "127.0.0.1:9999", "0.0.0.0:9999": "127.0.0.1:9999",
		"[::]:9999": "[::1]:9999", "127.0.0.2:8080": "127.0.0.2:8080",
		"[::1]:9999": "[::1]:9999", "/run/foo.sock": "unix//run/foo.sock",
		"@foo": "unix/@foo", "/run/foo bar.sock": "unix//run/foo bar.sock",
	} {
		t.Run(input, func(t *testing.T) {
			got, err := upstreamAddress(input)
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
	for _, input := range []string{"0", "65536", "localhost:9999", "vsock:2:9999", "/run/{env.SECRET}", "127.0.0.1:bad"} {
		if _, err := upstreamAddress(input); err == nil {
			t.Errorf("accepted invalid address %q", input)
		}
	}
}
