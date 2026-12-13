#!/usr/bin/env bash
# Usage: scripts/readme-example.sh README DIR
#
# Writes the Go program in README's section "Use the matching core" to
# DIR/main.go, and the output the section shows for it to DIR/want.txt.
set -euo pipefail

readme=$1
dir=$2
awk -v dir="$dir" '
	/^## / { section = ($0 == "## Use the matching core") }
	section && /^```go$/ { out = dir "/main.go"; next }
	section && /^```text$/ { out = dir "/want.txt"; next }
	/^```/ { out = ""; next }
	out != "" { print > out }
' "$readme"
if [[ ! -s $dir/main.go || ! -s $dir/want.txt ]]; then
	echo "readme-example.sh: no program or no output in the section of $readme" >&2
	exit 1
fi
