#!/bin/sh
# The built program against a real mergerfs pool of several disks, in containers:
#   ./test-pool.sh
# The container may mount (SYS_ADMIN, /dev/fuse); its disks are in memory.
# BUILD_HOST=user@host runs it there over SSH; BUILD_WRAP goes before docker.
set -eu
cd "$(dirname "$0")"
golang=golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e
debian=debian:trixie-slim
limits="--memory=1500m --memory-swap=1500m"
# mergerfs as MOS packages it
mergerfs=https://github.com/mos-nas/mos-mergerfs/releases/download/v2.42.0/mos-mergerfs_2.42.0_amd64.deb
tmp=$(mktemp -d "$PWD/pool.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
on() { # a command, here or on the build host
	if [ -n "${BUILD_HOST:-}" ]; then ssh "$BUILD_HOST" "${BUILD_WRAP:-} $1"; else sh -c "${BUILD_WRAP:-} $1"; fi
}
tar -c go.mod main.go internal |
	on "docker run --rm -i $limits $golang sh -euc 'mkdir /w; cd /w; tar x; CGO_ENABLED=0 go build -p 2 -o mos-mover . >&2; cat mos-mover'" >"$tmp/mos-mover"
cp test/pool.sh "$tmp/"
tar -C "$tmp" -c mos-mover pool.sh |
	on "docker run --rm -i $limits --cap-add SYS_ADMIN --security-opt apparmor=unconfined --device /dev/fuse $debian sh -euc 'mkdir -p /w /usr/bin/plugins; cd /w; tar x
		apt-get update -qq >&2; apt-get install -qq -y --no-install-recommends ca-certificates curl jq acl attr fuse3 >&2
		curl -fsSL -m 120 -o m.deb $mergerfs; curl -fsSL -m 60 -o m.md5 $mergerfs.md5
		test \$(md5sum m.deb | cut -c1-32) = \$(cut -c1-32 m.md5); dpkg -i m.deb >&2
		install -m 755 mos-mover /usr/bin/plugins/mos-mover; bash pool.sh'"
