package main

import (
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	_ "github.com/jsol/caddy-systemd-proxy"
)

func main() {
	caddycmd.Main()
}
