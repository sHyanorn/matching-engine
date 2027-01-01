#!/usr/bin/env bash
# Usage: bench-results/tls/run.sh OUT [ROUNDS]
#
# On Linux with Docker, openssl and stunnel 5: times orders over HTTP and OE1
# in clear and through TLS of Caddy, nginx, HAProxy and stunnel before the
# engine, all on this machine. Ten rounds in turns take about a minute
# (ways/main.go).
# OUT/env.txt gets the machine and the versions, OUT/ways.txt the figures.
set -euo pipefail
mkdir -p "$1"
out=$(realpath "$1")
here=$(realpath "$(dirname "$0")")
tmp=$(mktemp -d)
pids=() boxes=()
finish() {
	[ ${#pids[@]} = 0 ] || kill "${pids[@]}" 2> /dev/null || true
	[ ${#boxes[@]} = 0 ] || docker rm -f "${boxes[@]}" > /dev/null
	rm -rf "$tmp"
}
trap finish EXIT

(cd "$here/../.." && go build -o "$tmp/engine" ./cmd/engine)
(cd "$here" && go build -o "$tmp/ways" ./ways)

mkdir "$tmp/certs"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=localhost \
	-addext subjectAltName=DNS:localhost -keyout "$tmp/certs/key.pem" -out "$tmp/certs/cert.pem" 2> /dev/null
cat "$tmp/certs/cert.pem" "$tmp/certs/key.pem" > "$tmp/certs/both.pem"
chmod -R a+rX "$tmp" # the images run as users of their own
"$tmp/engine" keygen -keys "$tmp/keys" 1 "$tmp/client.key"

"$tmp/engine" -keys "$tmp/keys" -data "$tmp/data" -symbols A -addr 127.0.0.1:18080 -oe-addr 127.0.0.1:19000 > "$tmp/engine.out" 2> "$tmp/engine.log" &
pids+=($!)
until grep -q '^oe listening' "$tmp/engine.out"; do sleep 0.1; done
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
	echo "commit: $(git -C "$here" rev-parse HEAD)"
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
	"http,caddy,tls:127.0.0.1:20443,$p+$(inside caddy)" \
	"http,nginx,tls:127.0.0.1:21443,$p+$(inside nginx)" \
	"http,haproxy,tls:127.0.0.1:22443,$p+$(inside haproxy)" \
	"http,stunnel,tls:127.0.0.1:23443,$p+${pids[1]}" \
	"oe,plain,127.0.0.1:19000,$p" \
	"oe,nginx,tls:127.0.0.1:21444,$p+$(inside nginx)" \
	"oe,haproxy,tls:127.0.0.1:22444,$p+$(inside haproxy)" \
	"oe,stunnel,tls:127.0.0.1:23444,$p+${pids[1]}" | tee "$out/ways.txt"
