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
    printf '%s\n' 'images/parent-pins.json'
    printf '%s\n' 'examples/layers/README.md'
    exit 0
fi
mkdir -p "$out/staged/images"
printf '{}\n' > "$out/staged/images/parent-pins.json"
printf '["images/parent-pins.json"]' > "$out/destinations.json"
printf 'proposal\n' > "$out/summary.txt"
