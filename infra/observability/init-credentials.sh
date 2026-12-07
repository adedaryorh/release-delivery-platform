#!/bin/sh
set -eu

generate() {
    path=$1
    token=$2
    if [ -s "$path" ]; then
        return
    fi
    if [ -z "$token" ]; then
        raw=$(od -An -N32 -tx1 /dev/urandom)
        token=$(printf '%s' "$raw" | tr -d '[:space:]')
        [ "${#token}" -eq 64 ]
    fi
    tmp=$(mktemp "$path.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    printf '%s' "$token" > "$tmp"
    chmod 0444 "$tmp"
    mv "$tmp" "$path"
    trap - EXIT
}

metrics_token=${UPTECH_METRICS_TOKEN:-}
case "$metrics_token" in
    *[!A-Za-z0-9._~+/-]*) echo "UPTECH_METRICS_TOKEN must contain only bearer-token characters" >&2; exit 1 ;;
esac
if [ -n "$metrics_token" ] && [ "${#metrics_token}" -lt 32 ]; then
    echo "UPTECH_METRICS_TOKEN must contain at least 32 characters" >&2
    exit 1
fi
generate /metrics/token "$metrics_token"
generate /grafana/admin-password "${GRAFANA_ADMIN_PASSWORD:-}"
