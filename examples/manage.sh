#!/bin/sh
set -eu

usage() {
    printf '%s\n' "Usage: $0 install|remove"
    printf '%s\n' "install: build, install, enable and start the example system"
    printf '%s\n' "remove: stop and remove the examples, including persistent state and system identities"
}

if [ "$#" -ne 1 ]; then
    usage >&2
    exit 2
fi
case "$1" in
    install|remove) action=$1 ;;
    -h|--help|help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
esac

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)

root() {
    if [ "$(id -u)" -eq 0 ]; then
        "$@"
    else
        sudo -- "$@"
    fi
}

# Stop sockets before services so requests cannot reactivate a backend.
# The proxy's own frontend sockets (including the optional HTTPS ones) go first.
stop_examples() {
    for unit in caddy-example-proxy-https.socket caddy-example-proxy-http3.socket caddy-example-proxy.socket caddy-example-proxy.service \
        caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket caddy-example-stateful.socket \
        caddy-example-go-unix.service caddy-example-go-tcp.service caddy-example-nginx.service caddy-example-static.service caddy-example-stateful.service
    do
        state=$(root systemctl show --property=LoadState --value "$unit")
        if [ "$state" = loaded ]; then
            root systemctl stop "$unit"
        fi
    done
}

disable_examples() {
    for unit in caddy-example-proxy-https.socket caddy-example-proxy-http3.socket caddy-example-proxy.socket caddy-example-proxy.service \
        caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket caddy-example-stateful.socket
    do
        state=$(root systemctl show --property=LoadState --value "$unit")
        if [ "$state" = loaded ]; then
            root systemctl disable "$unit"
        fi
    done
}

# Refuse to remove identities that are still used by unrelated processes/users.
check_identities() {
    if account=$(getent passwd caddy-example-proxy); then
        uid=$(printf '%s\n' "$account" | cut -d: -f3)
        if root pgrep -u "$uid" >/dev/null; then
            echo "Refusing to remove caddy-example-proxy: processes still use UID $uid." >&2
            return 1
        else
            status=$?
            if [ "$status" -ne 1 ]; then
                echo "Could not check processes for UID $uid." >&2
                return 1
            fi
        fi
    else
        status=$?
        if [ "$status" -ne 2 ]; then
            echo "Could not check the caddy-example-proxy account." >&2
            return 1
        fi
    fi
    for group in caddy-example caddy-example-proxy; do
        if entry=$(getent group "$group"); then
            gid=$(printf '%s\n' "$entry" | cut -d: -f3)
            members=$(printf '%s\n' "$entry" | cut -d: -f4)
            if [ -n "$members" ]; then
                echo "Refusing to remove group $group: it has members ($members)." >&2
                return 1
            fi
            if ! accounts=$(getent passwd); then
                echo "Could not enumerate accounts to check group $group." >&2
                return 1
            fi
            if printf '%s\n' "$accounts" | awk -F: -v gid="$gid" \
                '$4 == gid && $1 != "caddy-example-proxy" { found = 1 } END { exit !found }'
            then
                echo "Refusing to remove group $group: another account uses it as its primary group." >&2
                return 1
            fi
        else
            status=$?
            if [ "$status" -ne 2 ]; then
                echo "Could not check group $group." >&2
                return 1
            fi
        fi
    done
}

if [ "$action" = install ]; then
    if [ ! -x /usr/sbin/nginx ]; then
        echo "Install nginx at /usr/sbin/nginx before installing the examples." >&2
        exit 1
    fi
    command -v curl >/dev/null || { echo "curl is required for the installation check." >&2; exit 1; }
    build_dir=$(mktemp -d)
    trap 'rm -f -- "$build_dir/hello" "$build_dir/static" "$build_dir/stateful" "$build_dir/caddy-systemd-proxy"; rmdir -- "$build_dir"' EXIT
    trap 'exit 1' HUP INT TERM
    (cd "$repo_dir" && go build -o "$build_dir/hello" ./examples/hello)
    (cd "$repo_dir" && go build -o "$build_dir/static" ./examples/static)
    (cd "$repo_dir" && go build -o "$build_dir/stateful" ./examples/stateful)
    (cd "$repo_dir" && go build -o "$build_dir/caddy-systemd-proxy" ./cmd/caddy-systemd-proxy)

    stop_examples
    root install -d /usr/local/libexec/caddy-systemd-example \
        /etc/caddy-systemd-example /usr/local/share/caddy-systemd-example/static
    root install -m 0755 "$build_dir/hello" "$build_dir/static" "$build_dir/stateful" "$build_dir/caddy-systemd-proxy" /usr/local/libexec/caddy-systemd-example/
    root install -m 0644 "$script_dir/Caddyfile" /etc/caddy-systemd-example/Caddyfile
    root install -m 0644 "$script_dir/nginx/nginx.conf" /etc/caddy-systemd-example/nginx.conf
    root install -m 0644 "$script_dir/nginx/html/index.html" /usr/local/share/caddy-systemd-example/index.html
    root install -m 0644 "$script_dir/static/html/index.html" /usr/local/share/caddy-systemd-example/static/index.html
    root install -m 0644 "$script_dir/systemd/caddy-example.conf" /usr/lib/sysusers.d/caddy-example.conf
    root systemd-sysusers /usr/lib/sysusers.d/caddy-example.conf
    root install -m 0644 \
        "$script_dir/systemd/caddy-example-go-unix.socket" "$script_dir/systemd/caddy-example-go-tcp.socket" \
        "$script_dir/systemd/caddy-example-nginx.socket" "$script_dir/systemd/caddy-example-go-unix.service" \
        "$script_dir/systemd/caddy-example-go-tcp.service" "$script_dir/systemd/caddy-example-nginx.service" \
        "$script_dir/systemd/caddy-example-static.socket" "$script_dir/systemd/caddy-example-static.service" \
        "$script_dir/systemd/caddy-example-stateful.socket" "$script_dir/systemd/caddy-example-stateful.service" \
        "$script_dir/systemd/caddy-example-proxy.service" \
        "$script_dir/systemd/frontend/caddy-example-proxy.socket" /etc/systemd/system/
    root systemctl daemon-reload
    root systemctl reset-failed caddy-example-proxy.service
    root systemctl enable --now caddy-example-go-unix.socket caddy-example-go-tcp.socket caddy-example-nginx.socket caddy-example-static.socket caddy-example-stateful.socket
    # systemd binds 127.0.0.1:1234 and passes it to Caddy as the "http" fd.
    root systemctl enable --now caddy-example-proxy.socket
    root systemctl enable --now caddy-example-proxy.service
    for host in go-unix.localhost go-tcp.localhost nginx.localhost static.localhost stateful.localhost; do
        attempts=0
        until curl --fail --silent --show-error --noproxy '*' --max-time 2 \
            --resolve "$host:1234:127.0.0.1" "http://$host:1234/" >/dev/null
        do
            attempts=$((attempts + 1))
            if [ "$attempts" -ge 10 ]; then
                echo "Health check failed for $host. Check the proxy and backend service journals." >&2
                exit 1
            fi
            sleep 1
        done
    done
    echo "Examples installed. Open http://go-unix.localhost:1234/, http://go-tcp.localhost:1234/, http://nginx.localhost:1234/, http://static.localhost:1234/ or http://stateful.localhost:1234/."
else
    echo "Removing example units, files, Caddy and counter state, and the caddy-example-proxy user and example groups."
    echo "Other applications using these identities or the example directories must be stopped first."
    stop_examples
    check_identities
    disable_examples
    root rm -f -- \
        /etc/systemd/system/caddy-example-go-unix.socket /etc/systemd/system/caddy-example-go-tcp.socket \
        /etc/systemd/system/caddy-example-nginx.socket /etc/systemd/system/caddy-example-static.socket /etc/systemd/system/caddy-example-stateful.socket \
        /etc/systemd/system/caddy-example-go-unix.service \
        /etc/systemd/system/caddy-example-go-tcp.service /etc/systemd/system/caddy-example-nginx.service \
        /etc/systemd/system/caddy-example-static.service /etc/systemd/system/caddy-example-stateful.service /etc/systemd/system/caddy-example-proxy.service \
        /etc/systemd/system/caddy-example-proxy.socket /etc/systemd/system/caddy-example-proxy-https.socket \
        /etc/systemd/system/caddy-example-proxy-http3.socket \
        /usr/lib/sysusers.d/caddy-example.conf
    root systemctl daemon-reload
    root rm -f -- /usr/local/libexec/caddy-systemd-example/hello \
        /usr/local/libexec/caddy-systemd-example/static \
        /usr/local/libexec/caddy-systemd-example/stateful \
        /usr/local/libexec/caddy-systemd-example/caddy-systemd-proxy \
        /etc/caddy-systemd-example/Caddyfile /etc/caddy-systemd-example/nginx.conf \
        /usr/local/share/caddy-systemd-example/index.html /usr/local/share/caddy-systemd-example/static/index.html
    # StateDirectory with DynamicUser normally uses /var/lib/private and a
    # symlink in /var/lib; remove both exact paths, including prior static state.
    root rm -rf -- /var/lib/private/caddy-example-proxy /var/lib/caddy-example-proxy
    root rm -rf -- /var/lib/private/caddy-example-stateful /var/lib/caddy-example-stateful
    for dir in /usr/local/libexec/caddy-systemd-example /etc/caddy-systemd-example /usr/local/share/caddy-systemd-example/static /usr/local/share/caddy-systemd-example; do
        if ! root rmdir -- "$dir"; then
            echo "Leaving nonempty or unavailable directory $dir." >&2
        fi
    done
    if getent passwd caddy-example-proxy >/dev/null; then
        root userdel caddy-example-proxy
    fi
    for group in caddy-example-proxy caddy-example; do
        if getent group "$group" >/dev/null; then
            root groupdel "$group"
        fi
    done
    echo "Examples removed."
fi
