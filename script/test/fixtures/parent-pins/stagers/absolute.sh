#!/bin/sh
set -eu
out=""
previous=""
for argument in "$@"; do
    if [ "$previous" = "--out" ]; then
        out=$argument
    fi
    previous=$argument
done
if [ -z "$out" ]; then
    printf '%s\n' '/etc/passwd'
    exit 0
fi
mkdir -p "$out/staged/etc"
printf 'x' > "$out/staged/etc/passwd"
printf '["/etc/passwd"]' > "$out/destinations.json"
printf 'proposal\n' > "$out/summary.txt"
