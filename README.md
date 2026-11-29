# Caddy-systemd-proxy

A Caddy v2 plugin that discovers active systemd sockets and automatically routes
their domain names to TCP or Unix socket HTTP backends. Inspired by
[caddy-docker-proxy](https://github.com/lucaslorentz/caddy-docker-proxy).

See the [local example system](examples/README.md) for Go Unix/TCP backends,
a Go static file server, socket-activated nginx, hardened service units, and HTTP-only Caddy on
`127.0.0.1:1234` (no ACME or public internet required). The example README also
explains [public HTTPS on ports 80 and 443](examples/README.md#public-https-on-ports-80-and-443),
including DNS and firewall setup.

## Build and run

Requires Go 1.25+ to build, and Linux with systemd and access to the system D-Bus
to run. The bundled executable includes Caddy's standard modules.

```sh
go build -o caddy-systemd-proxy ./cmd/caddy-systemd-proxy
./caddy-systemd-proxy systemd-proxy
```

Or build a custom Caddy executable with xcaddy:

```sh
xcaddy build --with github.com/jsol/caddy-systemd-proxy=.
./caddy systemd-proxy --caddyfile /etc/caddy/Caddyfile
```

The `systemd-proxy` command, **not** `caddy run`, enables discovery. Importing the
plugin registers this command and the `systemd_proxy` module marker; it is not a
Caddy app or an HTTP handler directive. There is no controller to configure in
the Caddyfile.

| Flag | Default | Purpose |
| --- | --- | --- |
| `--caddyfile` | none | Base Caddyfile containing global options and static sites |
| `--polling-interval` | `30s` | Full rescan, file edit detection, failed reload retry and bus reconnection interval; must be positive |

Generated sites are appended to the base Caddyfile, which is reread on each
rescan. Configure global options such as ACME email, ports, logging, storage and
DNS challenges there. Do not define the same domain in both the base file and a
socket's `[X-Caddy]` section. The command owns the complete running configuration:
manual admin API reloads can be replaced by the next discovery update.
Use this command without `--resume` so startup always reconciles actual sockets.

## Ubuntu package

The package is built from `debian/` with
[deb-tools](https://github.com/jsol/deb-tools), in an Ubuntu 26.04 container
(podman or docker, so it also works on non-Debian hosts such as Fedora). The
build runs the Go tests and fails if lintian reports errors or warnings:

```sh
~/git/github.com/jsol/deb-tools/build-deb.sh --lint
# Or choose the output directory:
OUT_DIR=/tmp/caddy-systemd-proxy-packages ~/git/github.com/jsol/deb-tools/build-deb.sh --lint
```

The output is `dist/caddy-systemd-proxy_<version>_amd64.deb`: the version from
`debian/changelog`, with a `+<commits>.g<sha>` suffix for untagged snapshot
builds. Pushing a tag that matches the changelog version releases the package
and publishes it to the apt repository (see `.github/workflows/deb.yml`).
Module downloads require network access unless `GOPROXY` points to a
reachable proxy.

The package installs `/usr/bin/caddy-systemd-proxy`, a base
`/etc/caddy-systemd-proxy/Caddyfile`, a static `caddy-systemd-proxy` system
user, and a hardened service with only `CAP_NET_BIND_SERVICE`. The service
listens on standard Caddy ports and is **not enabled or started** on install:

```sh
sudo apt install ./dist/caddy-systemd-proxy_0.1.0_amd64.deb
sudoedit /etc/caddy-systemd-proxy/Caddyfile
sudo systemctl enable --now caddy-systemd-proxy.service
```

Do not run it simultaneously with another service using ports 80 or 443. Unix
backend sockets need permissions for the `caddy-systemd-proxy` user or group.

## Configuration of services

Configure an ordinary systemd `.socket` unit. The backend must support systemd
socket activation and speak HTTP (or the explicitly configured upstream
protocol); this plugin does not implement the backend's socket activation.

For example, `/etc/systemd/system/foo.socket`:

```ini
[Unit]
Description=Foo Socket
PartOf=foo.service

[Socket]
ListenStream=127.0.0.1:9999

[Install]
WantedBy=sockets.target

[X-Caddy]
FQDN=foo.example.com example.com admin.example.com
```

For a Unix socket, replace `[Socket]` with:

```ini
[Socket]
ListenStream=/run/foo.sock
SocketUser=caddy
SocketGroup=caddy
SocketMode=0660
```

The matching `foo.service` must consume the listener passed by systemd. You can
also use `Service=` in the socket unit to select a different service.

Alternatively put metadata in
`/etc/systemd/system/foo.socket.d/10-caddy.conf`:

```ini
[X-Caddy]
FQDN=foo.example.com example.com admin.example.com
```

`X-` sections are ignored by systemd itself. Metadata belongs to the **socket**
unit or its drop-ins, not to the service unit.

After installing or editing unit files:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now foo.socket
# If ListenStream or another socket setting changed:
sudo systemctl restart foo.socket
```

Metadata changes are picked up after `daemon-reload` or by periodic rescans.
Listener changes require systemd to apply them; editing a file alone cannot
change an already-open socket.

### X-Caddy options

| Key | Default | Purpose |
| --- | --- | --- |
| `FQDN` | empty (not exposed) | Whitespace-separated DNS hostnames and aliases, without URL schemes, ports or paths |
| `UpstreamScheme` | `http` | `http`, `https`, or `h2c` (cleartext HTTP/2); applies to every listener, including Unix sockets |
| `TLSServerName` | empty | Upstream certificate name and SNI when using `https`, useful when dialing an IP or Unix socket |
| `TLS` | empty | Empty uses Caddy automatic HTTPS; `internal` uses Caddy's local CA; `off` explicitly serves HTTP only |

For a TLS-enabled backend:

```ini
[X-Caddy]
FQDN=foo.example.com
UpstreamScheme=https
TLSServerName=backend.example.com
```

Upstream certificate verification stays enabled; the backend must present a
certificate trusted by the Caddy process. For local development, `TLS=internal`
requires trusting Caddy's local CA on clients. `TLS=off` disables frontend HTTPS
only and does not affect the upstream protocol.

Repeated `FQDN=` lines append names; an empty `FQDN=` resets the list inherited
from earlier files. Scalar options use the last assignment, with empty values
restoring their defaults. The main fragment is read first, followed by the
effective drop-ins in the order systemd reports (including systemd's precedence
and masking rules). Comments (`#` or `;` at the start of a line) and backslash
line continuations are supported. Values are unquoted; inline comments are not
supported. Names are normalized to lowercase and deduplicated. Wildcard DNS
names such as `*.example.com` are supported, but public wildcard certificates
require a DNS challenge and the appropriate additional Caddy DNS provider module.
Unknown options and invalid values are logged and that socket is skipped.

## How it works

The controller subscribes to systemd D-Bus signals **before** taking an initial
snapshot. It scans loaded, **active** `.socket` units with a nonempty `[X-Caddy]`
`FQDN` list. An inactive, failed, stopped or removed socket has no generated
route. The service itself need not be running: connecting through Caddy can
trigger systemd socket activation.

The socket's effective `Listen` D-Bus property represents the `[Socket]`
`ListenStream=` configuration, including drop-in resets and resolved systemd
specifiers. Only stream listeners are used; datagrams, sequential-packet and
other non-HTTP listeners are ignored. TCP and IPv6 addresses, bare ports,
filesystem Unix sockets and abstract Unix sockets are supported. Wildcard binds
(`0.0.0.0`, `::` or a bare port) are dialed through loopback. Multiple supported
listeners are deduplicated and supplied as Caddy reverse-proxy upstreams; they
must all serve the same application/protocol and be reachable from Caddy's
network namespace.

Unit creation/removal, socket property/state changes and completion of
`daemon-reload` trigger a rescan, coalesced over 100 ms. Periodic rescans catch
missed signals and metadata/base-file edits. Config generation is deterministic;
unchanged JSON does not reload Caddy. Duplicate domain ownership between sockets
rejects the update rather than selecting an arbitrary backend. D-Bus/file access,
adaptation or Caddy load failures retain the last successfully loaded
configuration and are retried. Malformed socket metadata and unsupported
listeners are instead skipped with warnings. On bus disconnect, existing routes
remain in place until reconnection and reconciliation. SIGINT/SIGTERM stop the
controller and Caddy gracefully.

## Deployment and permissions

Run the executable as the Caddy user with a systemd service using `Type=simple`
and an `ExecStart` such as:

```ini
ExecStart=/usr/local/bin/caddy-systemd-proxy systemd-proxy --caddyfile /etc/caddy/Caddyfile
```

The user needs permission to read the effective unit fragments/drop-ins, query
and subscribe to systemd on the system bus, connect to backend sockets, and bind
Caddy's frontend ports (normally `CAP_NET_BIND_SERVICE` for 80/443, unless
systemd passes them in; see below). DNS records
must point to Caddy and public certificate issuance requires the usual reachable
challenge ports or a configured DNS challenge. No privilege to start/stop units
is needed. Protect unit metadata and the base Caddyfile as trusted configuration.

For Unix backends, Caddy needs directory traversal and socket connect permission.
Keep the socket visible in Caddy's mount namespace: `PrivateTmp=true` can hide
`/tmp` sockets; prefer `/run`. A Caddy unit sandbox must not block the system bus
or local backend networking. Do not run the normal Caddy service simultaneously
on the same frontend/admin ports.

## Frontend sockets from systemd

Caddy itself can be socket-activated: systemd binds the frontend ports and
passes them to the proxy, which then needs no `CAP_NET_BIND_SERVICE` and can be
denied all binding with `SocketBindDeny=any`. Restarting the proxy keeps the
ports open. Name each descriptor with `FileDescriptorName=`:

| Name | Socket | Used by |
|------|--------|---------|
| `http` | `ListenStream=`, e.g. 80 | `TLS=off` sites (HTTP/1.1), and the HTTPS redirect |
| `https` | `ListenStream=`, e.g. 443 | TLS sites (HTTP/1.1 and HTTP/2) |
| `http3` | `ListenDatagram=`, e.g. 443 | TLS sites (HTTP/3); requires `https` |

```ini
# caddy-proxy.socket (sockets with another name also need Service=caddy-proxy.service)
[Socket]
ListenStream=443
FileDescriptorName=https

[Install]
WantedBy=sockets.target
```

A name may be repeated (e.g. separate IPv4 and IPv6 sockets). Unnamed or
unknown descriptors, non-listening stream sockets and `Accept=yes` sockets are
rejected at startup. When `LISTEN_FDS` is present, generated sites bind only the
inherited descriptors (`bind fd/N` and `bind fdgram/N`); a site whose mode has
no matching descriptor (e.g. a TLS site without `https`) is skipped with a
warning. With both `http` and `https`, a generated `http://` catch-all on the
`http` descriptor redirects to HTTPS. Caddy's automatic redirect server is
disabled on every server because it would bind the numeric HTTP port. ACME
HTTP-01 and TLS-ALPN challenges are answered on the inherited sockets in the
host network namespace. Sites written in the base Caddyfile must add their own
`bind fd/N` directives; descriptor numbers follow systemd's order starting at 3.
Start the proxy after all its sockets are listening: descriptors are passed
only when the service starts. Without systemd descriptors the proxy binds ports
normally. See [the examples](examples/README.md) for local and public setups.

Backends can either use their own systemd Unix sockets (recommended, as in the
examples) or loopback TCP sockets reachable from the proxy's network namespace.
Placing the proxy and backends in one private network namespace
(`PrivateNetwork=yes` plus `JoinsNamespaceOf=`) is possible but fragile:
whichever unit starts first creates the namespace, and the proxy then cannot
reach a public ACME CA.

## Tests

```sh
go test ./...
go test -race ./...
go vet ./...
# Optional read-only discovery check against the host's real systemd:
CADDY_SYSTEMD_PROXY_TEST_HOST_BUS=1 go test -run TestHostSystemdDiscovery -v .
```

Integration tests launch a private `dbus-daemon` with a fake systemd API and
exercise real Caddy requests to TCP and Unix HTTP backends, state/removal/reload
signals, file polling and failed-update recovery. They use ephemeral ports,
disabled admin/config persistence and temporary storage; they do not change host
systemd units. D-Bus integration tests are skipped if `dbus-daemon` is unavailable.

