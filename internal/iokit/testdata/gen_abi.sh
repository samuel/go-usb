#!/bin/sh
# Regenerates abi_golden_darwin_test.go from the macOS SDK headers.
set -e
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
clang -o "$d/abi" testdata/abi.c
"$d/abi" > abi_golden_darwin_test.go
gofmt -w abi_golden_darwin_test.go
