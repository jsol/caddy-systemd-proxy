#!/bin/sh
# Build and lint the Ubuntu 26.04 amd64 package in Docker.
set -eu

if [ "$#" -gt 1 ]; then
    echo "Usage: $0 [output-directory]" >&2
    exit 2
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
out_dir=${1:-"$repo_dir/dist"}
image=caddy-systemd-proxy-deb:ubuntu-26.04

command -v docker >/dev/null || { echo "docker is required." >&2; exit 1; }
mkdir -p -- "$out_dir"
out_dir=$(CDPATH= cd -- "$out_dir" && pwd)

docker build --pull --platform linux/amd64 -t "$image" "$script_dir"

# Build from a clean copy as the invoking user, so outputs are not root-owned.
docker run --rm --platform linux/amd64 \
    --user "$(id -u):$(id -g)" \
    --env HOME=/tmp/home \
    --env GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
    --env GOMODCACHE=/tmp/go-mod \
    --volume "$repo_dir:/src:ro" \
    --volume "$out_dir:/out" \
    "$image" sh -euc '
        mkdir -p "$HOME" /tmp/build/caddy-systemd-proxy
        tar -C /src --anchored --exclude=./.git --exclude=./dist --exclude=./examples/bin \
            --exclude=./debian/.build --exclude=./caddy-systemd-proxy --exclude=./caddy \
            -cf - . | tar -C /tmp/build/caddy-systemd-proxy -xf -
        cd /tmp/build/caddy-systemd-proxy
        go mod download
        dpkg-buildpackage --build=binary --host-arch=amd64 --no-sign
        cd /tmp/build
        lintian --profile ubuntu --fail-on error,warning --info --display-info \
            caddy-systemd-proxy_*_amd64.deb
        cp caddy-systemd-proxy_*_amd64.deb /out/
    '

echo "Package written to $out_dir"
