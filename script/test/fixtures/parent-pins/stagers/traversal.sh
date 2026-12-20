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
    printf '%s\n' 'images/../../escape'
    exit 0
fi
mkdir -p "$out/staged"
printf '["images/../../escape"]' > "$out/destinations.json"
printf 'proposal\n' > "$out/summary.txt"
