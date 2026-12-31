#!/bin/sh
set -eu

install_remote_acp() {
    case "$(uname -s)" in
        Darwin) os=darwin ;;
        Linux)  os=linux ;;
        *) echo "remote-acp 仅支持 macOS 和 Linux" >&2; return 1 ;;
    esac
    case "$(uname -m)" in
        x86_64|amd64) arch=amd64 ;;
        arm64|aarch64) arch=arm64 ;;
        *) echo "remote-acp 仅支持 amd64 和 arm64" >&2; return 1 ;;
    esac
    if command -v sha256sum >/dev/null 2>&1; then
        set -- sha256sum
    elif command -v shasum >/dev/null 2>&1; then
        set -- shasum -a 256
    else
        echo "请先安装 sha256sum 或 shasum" >&2
        return 1
    fi

    dir=${REMOTE_ACP_INSTALL_DIR:-"$HOME/.local/bin"}
    asset=remote-acp-$os-$arch
    base=https://github.com/ninehills/remote-acp/releases/latest/download
    mkdir -p "$dir"
    if [ -d "$dir/remote-acp" ]; then
        echo "$dir/remote-acp 已是目录，请改用 REMOTE_ACP_INSTALL_DIR 指定安装位置" >&2
        return 1
    fi
    tmp=$(mktemp -d "$dir/.remote-acp.XXXXXXXX")
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    for file in "$asset" SHA256SUMS; do
        curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "$base/$file" -o "$tmp/$file"
    done
    expected=$(awk -v asset="$asset" '$2 == asset {print $1}' "$tmp/SHA256SUMS")
    actual=$("$@" < "$tmp/$asset")
    if [ -z "$expected" ] || [ "${actual%% *}" != "$expected" ]; then
        echo "$asset 的 SHA-256 校验失败，已终止安装" >&2
        return 1
    fi
    chmod 755 "$tmp/$asset"
    "$tmp/$asset" --version
    mv -f "$tmp/$asset" "$dir/remote-acp"
    printf '%s\n' "$dir/remote-acp"
}

install_remote_acp
