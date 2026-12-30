#!/usr/bin/env bash
# Usage: bench-results/tls/run.sh OUT [ROUNDS]
#
# On Linux with Docker, openssl and stunnel 5: times orders over HTTP and OE1
# in clear, through TLS of the engine itself (engine.diff on commit BASE), and
# through TLS of Caddy, nginx, HAProxy and stunnel before the engine, all on
# this machine. Ten rounds in turns take about two minutes (ways/main.go).
# OUT/env.txt gets the machine and the versions, OUT/ways.txt the figures.
set -euo pipefail
base=04e989d70b02a434fce6772d109d514d1d398e11
mkdir -p "$1"
out=$(realpath "$1")
here=$(realpath "$(dirname "$0")")
tmp=$(mktemp -d)
pids=() boxes=()
finish() {
	[ ${#pids[@]} = 0 ] || kill "${pids[@]}" 2> /dev/null || true
	[ ${#boxes[@]} = 0 ] || docker rm -f "${boxes[@]}" > /dev/null
	git -C "$here" worktree remove --force "$tmp/src" 2> /dev/null || true
	rm -rf "$tmp"
}
trap finish EXIT

git -C "$here" worktree add --quiet --detach "$tmp/src" "$base"
git -C "$tmp/src" apply "$here/engine.diff"
(cd "$tmp/src" && go build -o "$tmp/engine" ./cmd/engine)
(cd "$here" && go build -o "$tmp/ways" ./ways)

mkdir "$tmp/certs"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=localhost \
	-addext subjectAltName=DNS:localhost -keyout "$tmp/certs/key.pem" -out "$tmp/certs/cert.pem" 2> /dev/null
cat "$tmp/certs/cert.pem" "$tmp/certs/key.pem" > "$tmp/certs/both.pem"
chmod -R a+rX "$tmp" # the images run as users of their own
"$tmp/engine" keygen -keys "$tmp/keys" 1 "$tmp/client.key"

engine() { # NAME HTTP OE [FLAG...]
	local name=$1 http=$2 oe=$3
	shift 3
	"$tmp/engine" -keys "$tmp/keys" -data "$tmp/$name" -symbols A -addr "127.0.0.1:$http" -oe-addr "127.0.0.1:$oe" "$@" > "$tmp/$name.out" 2> "$tmp/$name.log" &
	pids+=($!)
	until grep -q '^oe listening' "$tmp/$name.out"; do sleep 0.1; done
}
engine clear 18080 19000
engine tls 18443 19443 -tls-cert "$tmp/certs/cert.pem" -tls-key "$tmp/certs/key.pem"
sed "s|/certs/|$tmp/certs/|" "$here/stunnel.conf" > "$tmp/stunnel.conf"
stunnel "$tmp/stunnel.conf" 2> "$tmp/stunnel.log" &
pids+=($!)

box() { # NAME IMAGE CONFIG TARGET: a proxy with its config
	docker run -d --name "tls-$1" --network host -v "$tmp/certs:/certs:ro" -v "$here/$3:$4:ro" "$2" > /dev/null
	boxes+=("tls-$1")
}
box caddy caddy:2 Caddyfile /etc/caddy/Caddyfile
box nginx nginx:1.30 nginx.conf /etc/nginx/nginx.conf
box haproxy haproxy:3.2 haproxy.cfg /usr/local/etc/haproxy/haproxy.cfg
sleep 3
inside() { docker top "tls-$1" -o pid | tail -n +2 | paste -sd+; } # the processes of a container

{
	echo "commit: $base with engine.diff"
	go version
	docker exec tls-caddy caddy version | sed 's/^/caddy /;s/ h1:.*//'
	docker exec tls-nginx nginx -v 2>&1
	docker exec tls-haproxy haproxy -v | head -1
	stunnel -version 2>&1 | grep -m1 "^stunnel"
	uname -srm
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
} > "$out/env.txt"

p=${pids[0]}
"$tmp/ways" "$tmp/client.key" "$tmp/certs/cert.pem" "${2:-10}" \
	"http,plain,127.0.0.1:18080,$p" \
	"http,engine,127.0.0.1:18443,${pids[1]}" \
	"http,caddy,127.0.0.1:20443,$p+$(inside caddy)" \
	"http,nginx,127.0.0.1:21443,$p+$(inside nginx)" \
	"http,haproxy,127.0.0.1:22443,$p+$(inside haproxy)" \
	"http,stunnel,127.0.0.1:23443,$p+${pids[2]}" \
	"oe,plain,127.0.0.1:19000,$p" \
	"oe,engine,127.0.0.1:19443,${pids[1]}" \
	"oe,nginx,127.0.0.1:21444,$p+$(inside nginx)" \
	"oe,haproxy,127.0.0.1:22444,$p+$(inside haproxy)" \
	"oe,stunnel,127.0.0.1:23444,$p+${pids[2]}" | tee "$out/ways.txt"
