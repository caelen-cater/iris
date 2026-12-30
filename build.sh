#!/bin/bash
# Build every release file into dist, like ./build.sh 2.1.0
set -euo pipefail
cd "$(dirname "$0")"

version=${1:?Give a version, like 2.1.0}
rm -rf dist
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 windows/arm64 windows/amd64; do
  os=${target%/*} arch=${target#*/} ext=
  if [ "$os" = windows ]; then ext=.exe; fi
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=${version#v}" -o "dist/iris-$os-$arch$ext" ./cmd/iris
done

# iris update refuses anything that isn't listed here
(cd dist && shasum -a 256 iris-* > checksums.txt)
