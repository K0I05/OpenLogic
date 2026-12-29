#!/bin/sh
# Builds release archives for Windows and Linux into dist/.
# Usage: scripts/build.sh [version]
set -eu
cd "$(dirname "$0")/.."
version=${1:-dev}
rm -rf dist
for target in windows/amd64 windows/arm64 linux/amd64 linux/arm64; do
	os=${target%/*} arch=${target#*/}
	name=openlogic-modbus-$version-$os-$arch
	dir=dist/$name
	mkdir -p "$dir"
	flags="-s -w -X github.com/K0I05/OpenLogic/internal/ui.Version=$version"
	# Without this, Windows opens a console beside the window.
	[ "$os" = windows ] && flags="$flags -H windowsgui"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$flags" -o "$dir/" ./cmd/...
	cp README.md LICENSE THIRD-PARTY.md "$dir/"
	if [ "$os" = windows ]; then
		(cd dist && zip -qr "$name.zip" "$name")
	else
		tar -C dist -czf "dist/$name.tar.gz" "$name"
	fi
	rm -r "$dir"
done
(cd dist && sha256sum ./* >SHA256SUMS && cat SHA256SUMS)
