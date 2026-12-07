#!/bin/sh
set -eu

bootstrap=/etc/caddy/caddy.json
saved="${XDG_CONFIG_HOME:-/config}/caddy/autosave.json"

if [ -f "$saved" ]; then
    listener=$(jq -er '.admin.listen | select(startswith("unix//run/uptech-caddy/"))' "$bootstrap")
    current=$(jq -r '.admin.listen // ""' "$saved")
    if [ "$current" != "$listener" ]; then
        updated=$(mktemp "$saved.XXXXXX")
        trap 'rm -f "$updated"' EXIT
        jq --arg listen "$listener" '.admin.listen = $listen' "$saved" > "$updated"
        mv "$updated" "$saved"
        trap - EXIT
    fi
fi

exec "$@"
