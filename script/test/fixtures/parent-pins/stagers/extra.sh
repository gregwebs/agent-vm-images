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
    exit 0
fi
mkdir -p "$out/staged/images" "$out/staged/examples/layers"
printf 'x\n' > "$out/staged/images/parent-pins.json"
printf 'x\n' > "$out/staged/examples/layers/extra"
printf '["images/parent-pins.json", "examples/layers/extra"]' > "$out/destinations.json"
printf 'proposal\n' > "$out/summary.txt"
