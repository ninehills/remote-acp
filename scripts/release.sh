#!/bin/sh
set -eu

tag=${1:?用法: scripts/release.sh vX.Y.Z}
if ! printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo "版本标签须为 vX.Y.Z" >&2
    exit 1
fi

mkdir -p dist
for os in darwin linux; do
    for arch in arm64 amd64; do
        GOOS=$os GOARCH=$arch make build VERSION="${tag#v}" BINARY="dist/remote-acp-$os-$arch"
    done
done

# 将安装脚本固定到同一版本，避免发布切换期间下载到不同版本的校验文件。
sed "s|/releases/latest/download|/releases/download/$tag|" install.sh > dist/install.sh
cd dist
set -- install.sh remote-acp-darwin-amd64 remote-acp-darwin-arm64 remote-acp-linux-amd64 remote-acp-linux-arm64
if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@" > SHA256SUMS
else
    shasum -a 256 "$@" > SHA256SUMS
fi
