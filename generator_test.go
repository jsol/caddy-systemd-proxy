package caddysystemdproxy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestGenerateTransports(t *testing.T) {
	for _, scheme := range []string{"http", "https", "h2c"} {
		t.Run(scheme, func(t *testing.T) {
			service := socketService{
				Name:      "foo.socket",
				Config:    serviceConfig{Domains: []string{"foo.example.com", "alias.example.com"}, Scheme: scheme, TLS: "off"},
				Upstreams: []string{"127.0.0.1:9999", "unix//run/foo bar.sock"},
			}
			if scheme == "https" {
				service.Config.TLSServerName = "backend.example.com"
			}
			config, err := generateConfig(nil, "", []socketService{service})
			if err != nil {
				t.Fatal(err)
			}
			var root map[string]any
			if err := json.Unmarshal(config, &root); err != nil {
				t.Fatal(err)
			}
			var proxy map[string]any
			var visit func(any)
			visit = func(node any) {
				switch n := node.(type) {
				case map[string]any:
					if n["handler"] == "reverse_proxy" {
						proxy = n
					}
					for _, child := range n {
						visit(child)
					}
				case []any:
					for _, child := range n {
						visit(child)
					}
				}
			}
			visit(root)
			if proxy == nil {
				t.Fatal("no reverse proxy handler")
			}
			want := []any{map[string]any{"dial": "127.0.0.1:9999"}, map[string]any{"dial": "unix//run/foo bar.sock"}}
			if !reflect.DeepEqual(proxy["upstreams"], want) {
				t.Fatalf("wrong upstreams: %v", proxy["upstreams"])
			}
			if scheme != "http" {
				transport := proxy["transport"].(map[string]any)
				if scheme == "https" && transport["tls"].(map[string]any)["server_name"] != "backend.example.com" {
					t.Fatalf("wrong TLS config: %v", transport)
				}
				if scheme == "h2c" && !reflect.DeepEqual(transport["versions"], []any{"h2c", "1.1"}) {
					t.Fatalf("wrong h2c versions: %v", transport)
				}
			}
		})
	}
}

func TestGenerateStableAndConflict(t *testing.T) {
	a := socketService{Name: "a.socket", Config: serviceConfig{Domains: []string{"a.example.com"}}, Upstreams: []string{"unix//run/a.sock"}}
	b := socketService{Name: "b.socket", Config: serviceConfig{Domains: []string{"b.example.com"}, TLS: "internal"}, Upstreams: []string{"127.0.0.1:9999"}}
	base := []byte("{\nadmin off\n}\nhttp://static.example.com {\nrespond \"static\"\n}\n")
	first, err := generateConfig(base, "", []socketService{b, a})
	if err != nil {
		t.Fatal(err)
	}
	second, err := generateConfig(base, "", []socketService{a, b})
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("configuration is not deterministic: %v", err)
	}
	if !bytes.Contains(first, []byte(`"body":"static"`)) || !bytes.Contains(first, []byte(`"module":"internal"`)) {
		t.Fatalf("base config or internal TLS missing: %s", first)
	}
	b.Config.Domains = a.Config.Domains
	if _, err := generateConfig(nil, "", []socketService{a, b}); err == nil {
		t.Fatal("duplicate domain ownership accepted")
	}
}
