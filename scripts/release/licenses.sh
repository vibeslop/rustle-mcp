#!/usr/bin/env bash
# The release binary embeds these alongside the notices in the source tree.
set -euo pipefail

printf 'Go\n\n'
cat "$(go env GOROOT)/LICENSE"

# Include Windows-only dependencies even when the release runs on Linux.
go mod download -json | jq -r '[.Path, .Version, .Dir] | @tsv' |
  while IFS=$'\t' read -r module version dir; do
    printf '\n\n%s %s\n\n' "$module" "$version"
    case "$module" in
      golang.zx2c4.com/wireguard) echo 'Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.' ;;
      golang.zx2c4.com/wintun) echo 'Copyright (C) 2017-2021 WireGuard LLC. All Rights Reserved.' ;;
    esac
    cat "$dir/LICENSE"
    if [ -f "$dir/NOTICE" ]; then cat "$dir/NOTICE"; fi
  done
