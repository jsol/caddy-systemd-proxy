# Local socket-activation example

Five systemd sockets are discovered by Caddy and served on **HTTP port 1234**:

| URL | Backend |
| --- | --- |
| `http://go-unix.localhost:1234` | Go hello page, inherited `/run/caddy-example-go.sock` |
| `http://nginx.localhost:1234` | nginx static page, inherited `/run/caddy-example-nginx.sock` |
| `http://go-tcp.localhost:1234` | Go hello page, inherited `127.0.0.1:9123` |
| `http://static.localhost:1234` | Go static files from its working directory, inherited `/run/caddy-example-static.sock` |
| `http://stateful.localhost:1234` | Go persistent counter, inherited `/run/caddy-example-stateful.sock` |

Both Go services use the same small [server](hello/main.go): it validates
`LISTEN_PID`/`LISTEN_FDS` and adopts descriptor 3 with `net.FileListener`. It never
calls `net.Listen` or chooses its own address. The socket units own the addresses;
the `.service` processes are launched only when a connection arrives.

The separate [Go static server](static/main.go) also inherits a listener, and
serves files from its **current working directory**. Its matching
[service](systemd/caddy-example-static.service) sets `WorkingDirectory` to
`/usr/local/share/caddy-systemd-example/static`; the matching
[socket](systemd/caddy-example-static.socket) supplies its domain and Unix
listener. The installer places [an example page](static/html/index.html) there.
Replace or add files in that directory as an administrator, or change
`WorkingDirectory` to another absolute, readable directory and restart the
service. With `DynamicUser=yes` and `ProtectHome=yes`, files under `/home` are
not accessible; directories and files must be traversable/readable by the
dynamic user. Keep the content directory root-owned and non-writable by the
service.

The static server supports GET and HEAD, serves `index.html` for a directory,
and otherwise lists readable directories. It can expose dotfiles and has **no
authentication**: put only public content in its working directory. File lookups
are confined to that directory tree, including symlinks, but mounts inside it
are still accessible. The HTTP frontend is local by default; the HTTPS
instructions below make the content public.

The [persistent counter](stateful/main.go) demonstrates writable state with a
dynamic user. Its [service](systemd/caddy-example-stateful.service) declares
`StateDirectory=caddy-example-stateful`; systemd creates and manages
`/var/lib/caddy-example-stateful`, supplies its path in `STATE_DIRECTORY`, and
keeps it writable despite `ProtectSystem=strict`. With `DynamicUser=yes`,
systemd normally stores the actual data in `/var/lib/private` and manages
access when the transient UID changes. The counter writes a temporary file,
syncs it, atomically renames it to `counter`, and syncs the directory. Updates
survive service restarts and reinstallations, but **removal deletes the state**.
This illustrates where a SQLite database could live, not a SQLite implementation;
its database and any journal/WAL files must all reside in the state directory.

Open the counter page and press **Increment**, then run
`sudo systemctl restart caddy-example-stateful.service` and reload the page.
The value remains. This demonstration has **no authentication or CSRF
protection**; anyone who can reach it can change the counter. Do not expose it
publicly without adding appropriate access controls.

Caddy does not open port 1234 itself. The
[frontend socket](systemd/frontend/caddy-example-proxy.socket) makes systemd
listen on `127.0.0.1:1234` and pass the descriptor to the proxy with
`FileDescriptorName=http`; the plugin binds generated HTTP sites to it. The
[Caddyfile](Caddyfile) disables automatic HTTPS, admin access and config
persistence. Sites written directly in the base Caddyfile must bind the
descriptor themselves (`bind fd/3 { protocols h1 }` when it is the only one). Each socket also sets `[X-Caddy] TLS=off`
to explicitly generate HTTP sites instead of HTTPS sites. No ACME, certificates,
DNS provider or internet reachability is required.

## Tip: try the Go server without installing units

`systemd-socket-activate` can supply a listening socket without root or a running
systemd service manager. From the repository root:

```sh
mkdir -p examples/bin
go build -o examples/bin/hello ./examples/hello
systemd-socket-activate -l 127.0.0.1:8080 -- ./examples/bin/hello
```

Open **http://127.0.0.1:8080/** in your browser. The first connection launches the
Go server; Ctrl+C stops it. This tests the backend directly, without Caddy.

Use the compiled binary, not `go run`: socket activation sets `LISTEN_PID` for
the launched process, and the Go launcher would get in the way. This requires
the `systemd-socket-activate` tool, but no unit files or server code changes.

## Install

Requires Linux/systemd with `DynamicUser` support, Go 1.25+, and nginx at
`/usr/sbin/nginx` (adjust `ExecStart` if your distribution uses another path).
Install your distribution's nginx package first, but there is no need to start
its regular `nginx.service`. These examples use a separate config, PID file and
sockets and do not modify the packaged nginx configuration.

From the repository root:

```sh
./examples/manage.sh install
```

The script builds as the invoking user, uses `sudo` for system-level operations
(or runs directly as root), creates the system account and groups, and enables
and starts the proxy, its frontend socket and the backend sockets at boot. It uses `curl` to verify all five
routes, which starts the backends via socket activation. Port 1234 and backend
port 9123 must be free; nginx and curl must already be installed.
Reinstalling stops the example services and **overwrites** their installed
units (including the proxy's frontend socket), Caddyfile, nginx configuration, example index pages and binaries; it preserves Caddy
and counter state. The backend socket units remain independent of the proxy.

To add another application, install its `.service` and `.socket` files, put its
hostnames and `TLS=off` in the socket's `[X-Caddy]` section, then run
`sudo systemctl daemon-reload` and `sudo systemctl enable --now your-app.socket`.
Caddy discovers it without changing or restarting the proxy service. Its
hostname must be unique, and Caddy must be allowed to connect to the listener
(for example, give a Unix socket `SocketGroup=caddy-example` and
`SocketMode=0660`). Configure the backend service for socket activation.

To upgrade an existing installation, run `./examples/manage.sh install` again.

## Public HTTPS on ports 80 and 443

This is an **alternative** to the default loopback-only example. It exposes the
example pages publicly and automatically obtains publicly trusted certificates;
the pages have no authentication and the counter can be changed by anyone.
Disable the stateful socket or add access controls before exposing it publicly.
Do not use these instructions unless you want the pages reachable from the
internet. This does not expose the backend TCP port
9123, the Unix sockets, or Caddy's disabled admin API.

1. Install the local example first, as above. If you also choose to expose the
   unprotected counter, obtain five DNS names under a
   domain you control, for example `go-unix.example.com`,
   `go-tcp.example.com`, `nginx.example.com`, `static.example.com`, and
   `stateful.example.com`. Replace these example names
   everywhere below. Point their public A records to this server's public IPv4
   address; add AAAA records only if IPv6 also reaches this server. Ensure ports
   80/TCP and 443/TCP are free, reachable from the internet and forwarded to
   this machine by any router/NAT or cloud firewall. Allow 443/UDP as well for
   HTTP/3. Caddy needs outbound DNS and HTTPS access to obtain/renew
   certificates. The default `*.localhost` names and `example.com` placeholders
   cannot obtain your public certificates.

2. Configure UFW, if you use it. **Before enabling or changing firewall rules
   remotely**, ensure your current SSH port is allowed, and retain console access
   in case of lockout. Inspect `sudo ufw status verbose`, then add:

   ```sh
   sudo ufw allow 80/tcp
   sudo ufw allow 443/tcp
   sudo ufw allow 443/udp
   sudo ufw status verbose
   ```

   If UFW is inactive, these rules alone do not enable filtering. Enable UFW
   only after reviewing its existing rules and allowing your actual SSH port
   (for example `sudo ufw allow 22/tcp` **only** if SSH uses port 22).
   Other host, router or cloud firewalls must also permit the traffic. Port
   443/UDP is for HTTP/3; ordinary HTTPS uses 443/TCP, and 80/TCP is needed for
   HTTP-to-HTTPS redirects and the usual ACME HTTP challenge. Do not open 9123.

3. Stop the proxy while changing the configuration. From the repository root,
   install the HTTPS base Caddyfile, then edit its `email` to your own contact
   address:

   ```sh
   sudo systemctl stop caddy-example-proxy.service
   sudo systemctl disable --now caddy-example-stateful.socket
   sudo systemctl stop caddy-example-stateful.service
   sudo install -m 0644 examples/Caddyfile.https /etc/caddy-systemd-example/Caddyfile
   sudoedit /etc/caddy-systemd-example/Caddyfile
   ```

   This file deliberately omits the local example's `auto_https off`, so
   generated sites use automatic HTTPS. systemd frontend sockets (step 5)
   supply ports 80 and 443; the socket units supply the site blocks.

4. Add socket drop-ins with your public names. The empty `FQDN=` removes the
   original localhost hostname; empty `TLS=` clears `TLS=off` and restores
   automatic HTTPS. Do **not** put a URL scheme or port in `FQDN`.

   ```sh
   sudo install -d /etc/systemd/system/caddy-example-go-unix.socket.d \
       /etc/systemd/system/caddy-example-go-tcp.socket.d \
       /etc/systemd/system/caddy-example-nginx.socket.d \
       /etc/systemd/system/caddy-example-static.socket.d \
       /etc/systemd/system/caddy-example-stateful.socket.d
   sudo tee /etc/systemd/system/caddy-example-go-unix.socket.d/10-https.conf >/dev/null <<'EOF'
   [X-Caddy]
   FQDN=
   FQDN=go-unix.example.com
   TLS=
   EOF
   sudo tee /etc/systemd/system/caddy-example-go-tcp.socket.d/10-https.conf >/dev/null <<'EOF'
   [X-Caddy]
   FQDN=
   FQDN=go-tcp.example.com
   TLS=
   EOF
   sudo tee /etc/systemd/system/caddy-example-nginx.socket.d/10-https.conf >/dev/null <<'EOF'
   [X-Caddy]
   FQDN=
   FQDN=nginx.example.com
   TLS=
   EOF
   sudo tee /etc/systemd/system/caddy-example-static.socket.d/10-https.conf >/dev/null <<'EOF'
   [X-Caddy]
   FQDN=
   FQDN=static.example.com
   TLS=
   EOF
   sudo tee /etc/systemd/system/caddy-example-stateful.socket.d/10-https.conf >/dev/null <<'EOF'
   [X-Caddy]
   FQDN=
   FQDN=stateful.example.com
   TLS=
   EOF
   sudo chmod 0644 /etc/systemd/system/caddy-example-go-unix.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-go-tcp.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-nginx.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-static.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-stateful.socket.d/10-https.conf
   sudoedit /etc/systemd/system/caddy-example-go-unix.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-go-tcp.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-nginx.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-static.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-stateful.socket.d/10-https.conf
   ```

   Replace the placeholder hostnames in the five installed drop-ins before
   continuing. If you do not want the counter exposed, omit its drop-in and
   keep its socket stopped and disabled. The proxy user must be able to read
   these files.

5. Let systemd bind the public ports and pass them to the proxy. A drop-in
   moves the existing `http` frontend socket from `127.0.0.1:1234` to port 80,
   and two extra frontend sockets provide `https` (443/TCP) and `http3`
   (443/UDP). The proxy has no capabilities and cannot bind ports itself
   (`SocketBindDeny=any`); PID 1 binds them as root:

   ```sh
   sudo install -d /etc/systemd/system/caddy-example-proxy.socket.d
   sudo install -m 0644 examples/systemd/frontend/https/caddy-example-proxy.socket.d/10-https.conf \
       /etc/systemd/system/caddy-example-proxy.socket.d/10-https.conf
   sudo install -m 0644 examples/systemd/frontend/https/caddy-example-proxy-https.socket \
       examples/systemd/frontend/https/caddy-example-proxy-http3.socket /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl stop caddy-example-proxy.socket caddy-example-proxy.service
   sudo systemctl enable --now caddy-example-proxy.socket \
       caddy-example-proxy-https.socket caddy-example-proxy-http3.socket
   sudo systemctl enable --now caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket
   sudo systemctl start caddy-example-proxy.service
   ```

   Only if you deliberately want to expose the unprotected counter, also run
   `sudo systemctl enable --now caddy-example-stateful.socket`.

   The proxy service must start **after** all three frontend sockets listen;
   systemd hands descriptors over only when the service starts. Generated
   HTTPS sites bind the `https` and `http3` descriptors, and a generated
   catch-all on the `http` descriptor redirects to HTTPS and answers ACME
   HTTP challenges. Caddy's own automatic redirect server is disabled because
   it would try to bind port 80 itself. Backend services keep their existing
   sandboxing. No backend socket restart is needed solely for the
   `[X-Caddy]` metadata changes.

6. From a separate network, test your real names:

   ```sh
   curl -I http://go-unix.example.com/
   curl -v https://go-unix.example.com/
   curl -v https://go-tcp.example.com/
   curl -v https://nginx.example.com/
   curl -v https://static.example.com/
   # Only if deliberately exposed:
   curl -v https://stateful.example.com/
   ```

   HTTP should redirect to HTTPS, and HTTPS should validate a public
   certificate and return the example page. Check HTTP/3 with a curl build
   supporting `--http3-only`, e.g. `curl --http3-only -I
   https://go-unix.example.com/`. If issuance fails, check
   `sudo journalctl -u caddy-example-proxy.service -b --no-pager`, public DNS
   and inbound/outbound connectivity. Certificate issuance can take time.

For a machine that is not publicly reachable, use the local HTTP example, or
set `TLS=internal` for the socket names and distribute/trust Caddy's local CA on
every client; that produces **private**, not publicly trusted, certificates.
Public certificates via DNS challenges are another option but require a DNS
provider plugin and credentials; the bundled executable does not include one.

The install script always reinstalls the HTTP-only base Caddyfile and checks
the original localhost routes, so **do not rerun it while the HTTPS drop-ins
are active**. To return to the local example, run
`sudo systemctl disable --now caddy-example-proxy-https.socket caddy-example-proxy-http3.socket`,
stop `caddy-example-proxy.service` and `caddy-example-proxy.socket`, remove
the two HTTPS socket units and the six `10-https.conf` files created above
(five backend drop-ins and the proxy socket drop-in), restore `examples/Caddyfile` to
`/etc/caddy-systemd-example/Caddyfile`, run `sudo systemctl daemon-reload`,
re-enable the counter socket with
`sudo systemctl enable --now caddy-example-stateful.socket`, and start
`caddy-example-proxy.socket` then `caddy-example-proxy.service`. The install/remove script does not delete drop-ins or
modify UFW; remove any firewall rules you added only if no other service needs
them.

## Try it

Modern browsers resolve `*.localhost` locally. These curl commands explicitly
resolve to IPv4 loopback, so no `/etc/hosts` edits are needed:

```sh
curl --noproxy '*' --resolve go-unix.localhost:1234:127.0.0.1 http://go-unix.localhost:1234/
curl --noproxy '*' --resolve nginx.localhost:1234:127.0.0.1 http://nginx.localhost:1234/
curl --noproxy '*' --resolve go-tcp.localhost:1234:127.0.0.1 http://go-tcp.localhost:1234/
curl --noproxy '*' --resolve static.localhost:1234:127.0.0.1 http://static.localhost:1234/
curl --noproxy '*' --resolve stateful.localhost:1234:127.0.0.1 http://stateful.localhost:1234/
```

The first request activates each backend. See socket/service state and logs with:

```sh
systemctl status caddy-example-proxy.socket caddy-example-proxy.service caddy-example-go-unix.socket \
    caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket \
    caddy-example-stateful.socket
journalctl -u caddy-example-proxy.service -u caddy-example-go-unix.service \
    -u caddy-example-go-tcp.service -u caddy-example-nginx.service \
    -u caddy-example-static.service -u caddy-example-stateful.service -f
```

nginx serves [this static page](nginx/html/index.html). Its service sets
`Environment="NGINX=3;"` so nginx reuses descriptor 3 rather than trying to bind
the socket itself. This is nginx's inherited-socket mechanism, not native
`LISTEN_FDS` support. A trailing `;` or `:` is required: **`NGINX=3:4` is not
correct for one socket**; two descriptors would be `NGINX=3:4;`.
The nginx `listen unix:...` address must match the systemd socket exactly.
Do not add another socket to the service without updating the descriptor list.
Access logging is disabled; error logs go directly to stderr/the journal rather
than reopening `/dev/stdout`, which is not supported for journald's socket.
See nginx's [inherited socket parser](https://github.com/nginx/nginx/blob/master/src/core/nginx.c)
and [live-upgrade mechanism](https://nginx.org/en/docs/control.html#upgrade).

## Users and hardening

The five backend services use `DynamicUser=yes`, with identities allocated at
start and released at stop. The proxy also uses `DynamicUser=yes` for its
sandboxing, but `systemd-sysusers` pre-creates its dedicated
`caddy-example-proxy` user and primary group, which systemd then reuses. This
static account is needed because some system D-Bus daemons reject connections
from transient UIDs. A separate permanent `caddy-example` group controls socket
access. PID 1 creates the Unix sockets as root with that group and mode `0660`;
Caddy joins it through `SupplementaryGroups`. Backends need no group membership
because they inherit already-open descriptors. Socket paths sit outside
backend-owned runtime directories so service restarts do not remove them. nginx
can write only its own runtime directory, not the socket's parent directory.

The units use read-only system files, hidden home directories, private temporary
directories and devices, no capabilities, no privilege escalation, address-family
and syscall restrictions, and other systemd sandboxing. The backends also have
`PrivateNetwork=yes`: even the TCP backend can accept the descriptor PID 1 opened
in the host network namespace, but cannot create new host-network connections.
Caddy deliberately keeps host networking so it can reach `127.0.0.1:9123`
(and the ACME CA in HTTPS mode), but it never binds a port: systemd opens the
frontend socket and `SocketBindDeny=any` forbids the proxy from binding any IP
port itself. Restarting the proxy service keeps the frontend socket open, so
connections queue rather than being refused. Its persistent state is confined to
`/var/lib/caddy-example-proxy`. The counter's persistent state is confined to
its own systemd-managed directory. No service requires root or bind-port capabilities, even for ports 80 and 443.

The unit files and their drop-ins must remain readable by the proxy's system
user. D-Bus policy must allow querying/subscribing to the systemd manager. The
proxy discovers *all* opted-in active sockets on the host, not just these examples.
Stop other opted-in sockets if you want an isolated demonstration.

If startup fails, inspect `sudo journalctl -u caddy-example-proxy.service -b
--no-pager`. Reinstalling also upgrades an earlier transient-user installation
without deleting its systemd-managed state.

## Change or stop the example

After editing unit metadata, run `sudo systemctl daemon-reload`. After changing a
`ListenStream`, restart its socket **and service** so the backend adopts the new
descriptor. Update nginx's `listen` address too if its socket path changes.
The same applies to the proxy's frontend sockets: stop the proxy service,
restart the frontend socket(s), then start the service again.
The plugin rescans base Caddyfile and metadata edits periodically.

Stop both sockets and services to prevent socket activation from restarting them:

```sh
sudo systemctl stop caddy-example-proxy.socket caddy-example-proxy.service \
    caddy-example-go-unix.socket caddy-example-go-unix.service \
    caddy-example-go-tcp.socket caddy-example-go-tcp.service \
    caddy-example-nginx.socket caddy-example-nginx.service \
    caddy-example-static.socket caddy-example-static.service \
    caddy-example-stateful.socket caddy-example-stateful.service
# Disable boot activation for the proxy and sockets:
sudo systemctl disable caddy-example-proxy.socket caddy-example-proxy.service
sudo systemctl disable caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket caddy-example-stateful.socket
```

The examples' state directories are retained by systemd. Installed files and the
system user and groups are also retained; stopping does not uninstall them.

To completely remove the examples instead, run:

```sh
./examples/manage.sh remove
```

**Removal deletes** the example unit files, binaries, installed config and page,
the example's Caddy state under `/var/lib/caddy-example-proxy` (including
systemd's `/var/lib/private/caddy-example-proxy`), the counter state under
`/var/lib/caddy-example-stateful` and `/var/lib/private/caddy-example-stateful`,
the `caddy-example-proxy`
system user and the `caddy-example-proxy` and `caddy-example` groups. It stops
and disables the example units first. It does not remove other files added to the
example directories, systemd drop-ins, nginx itself, or separately installed
services. Do not share the example identities or state with other applications:
removal refuses to delete identities if the proxy user still has running
processes, or either group has explicit members or another user's primary group.
It cannot detect all other references, such as a service's supplementary group.
Fix any such use before removal; a failed check leaves example services stopped
but preserves files and state.

## Validate without installing

From the repository root:

```sh
go test ./examples/hello ./examples/static ./examples/stateful
go test -run TestExampleConfiguration .
./examples/bin/caddy-systemd-proxy adapt --config examples/Caddyfile --adapter caddyfile
```

Tests pass real TCP and Unix listening descriptors to subprocesses and exercise
HTTP responses. If nginx is available, they also run it with `NGINX=3;` against
an inherited Unix socket and temporary configuration/static files. Nothing is
installed into system directories and no host units are started by these tests.
