#!/bin/sh
set -eu
umask 077

backend=$1
agent=$2
shift 2
case "$backend" in codex|agy) ;; *) exit 2 ;; esac

dir="$PWD/.local/verify"
out="$dir/$backend-local-tck"
tmp=$(mktemp -d "$dir/$backend.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
ln "$dir/tck-cli" "$tmp/$backend"
ln -s "$(command -v stty)" "$tmp/stty"

if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$agent" "$dir/tck-cli" "$0" Makefile > "$tmp/key"
else
    shasum -a 256 "$agent" "$dir/tck-cli" "$0" Makefile > "$tmp/key"
fi
printf '%s\n' "$@" >> "$tmp/key"
if [ "${TCK_FORCE:-}" != 1 ] && [ -s "$out.json" ] && [ -s "$out.log" ] && cmp -s "$tmp/key" "$out.key"; then
    echo "本地 TCK ($backend) 复用上次通过的结果，设置 TCK_FORCE=1 可重跑"
    exit 0
fi

echo "本地 TCK ($backend) 使用测试 CLI，不调用云端"
rm -f "$out.key" "$out.json"
"$@" --protocol-version 1 --timeout 5 --test-timeout 20 --close-grace 1 \
    --agent-env PATH="$tmp" --agent-env REMOTE_ACP_PTY_TEST=tck \
    --cancel-prompt 'TCK wait for cancel' --subagent-cancel-prompt 'TCK wait for cancel' \
    --report-json "$out.json" -- "$agent" "$backend" --db "$tmp/tck.sqlite" > "$out.log" 2>&1 || {
    status=$?
    cat "$out.log"
    exit "$status"
}
test -s "$out.json"
mv "$tmp/key" "$out.key"
printf '%s ' "$backend"
tail -n 1 "$out.log"
