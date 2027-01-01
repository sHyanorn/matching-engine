#!/usr/bin/env bash
# Usage: bench-results/keys/orders.sh OUT [ROUNDS]
#
# On Linux, from a clone of this repository with its history: times orders
# over HTTP and OE1 on the engine before the keys could be read again
# (49d8f11, "before", and "same", a second one of it) and on the commit
# checked out ("now"), in turns within one run (../tls/ways). The rule for the
# figures is in D147. 30 rounds take about three minutes.
set -euo pipefail
mkdir -p "$1"
out=$(realpath "$1")
here=$(realpath "$(dirname "$0")")
tmp=$(mktemp -d)
pids=()
finish() {
	[ ${#pids[@]} = 0 ] || kill "${pids[@]}" 2> /dev/null || true
	git -C "$here" worktree remove --force "$tmp/src" 2> /dev/null || true
	rm -rf "$tmp"
}
trap finish EXIT
git -C "$here" worktree add --quiet --detach "$tmp/src" 49d8f1153a06b573525f94ad710dfaf3618901d8
(cd "$tmp/src" && go build -o "$tmp/before" ./cmd/engine)
cp "$tmp/before" "$tmp/same"
(cd "$here/../.." && go build -o "$tmp/now" ./cmd/engine)
(cd "$here" && go build -o "$tmp/ways" ../tls/ways)
"$tmp/now" keygen -keys "$tmp/keys" 1 "$tmp/client.key"
"$tmp/now" keygen -keys "$tmp/keys" operator "$tmp/operator.key"
port=18080
over_http=() over_oe=()
for name in before same now; do
	"$tmp/$name" -keys "$tmp/keys" -data "$tmp/$name.data" -symbols A -addr "127.0.0.1:$port" -oe-addr "127.0.0.1:$((port + 1000))" > "$tmp/$name.out" 2> "$tmp/$name.log" &
	pids+=($!)
	until grep -q '^oe listening' "$tmp/$name.out"; do sleep 0.1; done
	over_http+=("http,$name,127.0.0.1:$port,$!")
	over_oe+=("oe,$name,127.0.0.1:$((port + 1000)),$!")
	port=$((port + 1))
done
{
	echo "commit: $(git -C "$here" rev-parse HEAD)"
	go version
	uname -srm
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
} > "$out/env.txt"
"$tmp/ways" -one 3000 -each 1500 "$tmp/client.key" /dev/null "${2:-30}" "${over_http[@]}" "${over_oe[@]}" | tee "$out/orders.txt"
