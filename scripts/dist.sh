#!/bin/sh
# Builds what a release carries: one archive for each system, and their checksums.
# usage: scripts/dist.sh v0.1.0   (writes dist/)
set -eu
cd "$(dirname "$0")/.."
version=${1:?usage: scripts/dist.sh v0.1.0}
case $version in
v[0-9]*.[0-9]*.[0-9]*) ;;
*) echo "dist: a version looks like v0.1.0; got $version" >&2; exit 2 ;;
esac

rm -rf dist
mkdir dist
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The fonts are inside the binary, so their terms go with it, where NOTICE says they are.
terms=$(find ui/hw -name OFL.txt -o -path ui/hw/LICENSE -o -path ui/hw/NOTICE)

for target in darwin_arm64 darwin_amd64 linux_arm64 linux_amd64; do
	# No cgo: one Linux build then runs on any distribution.
	CGO_ENABLED=0 GOOS=${target%_*} GOARCH=${target#*_} \
		go build -trimpath -ldflags "-s -w -X main.version=${version#v}" -o "$work/handwheel" ./cmd/handwheel
	# The name carries no version, so one address always leads to the latest.
	# shellcheck disable=SC2086 # one word for each file, and none holds a space
	tar -czf "dist/handwheel_$target.tar.gz" -C "$work" handwheel -C "$PWD" README.md LICENSE NOTICE $terms
done

cd dist
if command -v sha256sum >/dev/null; then sha256sum ./*.tar.gz; else shasum -a 256 ./*.tar.gz; fi | sed 's| \./| |' >checksums.txt
cat checksums.txt
