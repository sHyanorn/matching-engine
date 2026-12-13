#!/usr/bin/env bash
# Copies the licence, notice and patent files of everything the engine and
# loadgen binaries hold into OUT, for the image (D062): OUT/LICENSE is this
# repository's, OUT/go/ the Go distribution's, and OUT/MODULE@VERSION/ each
# linked module's, for the GOOS and GOARCH of the environment. It fails if a
# linked module has no licence file. Run it from the repository root.
#
#   scripts/licenses.sh OUT
set -euo pipefail
shopt -s nullglob

out=${1:?usage: scripts/licenses.sh OUT}
mkdir -p "$out/go"
cp LICENSE "$out/LICENSE"
goroot=$(go env GOROOT)
cp "$goroot/LICENSE" "$goroot/PATENTS" "$out/go/"
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/engine ./cmd/loadgen |
	sort -u |
	while read -r mod dir; do
		files=("$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE* "$dir"/PATENTS*)
		if [ ${#files[@]} -eq 0 ]; then
			echo "licenses: $mod has no licence file" >&2
			exit 1
		fi
		mkdir -p "$out/$mod"
		cp "${files[@]}" "$out/$mod/"
	done
