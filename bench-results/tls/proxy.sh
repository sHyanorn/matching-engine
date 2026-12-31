#!/usr/bin/env bash
# Usage: bench-results/tls/proxy.sh OUT PART
#
# On Linux as root with Docker, openssl and iptables: what the nginx of
# docs/tls does to connections. The image that docs/tls/compose.yaml names has
# to be there, built from the commit under test. hold/main.go is the client.
# It writes OUT/PART.txt. The parts:
#
#   idle    16 minutes without an order, beside an nginx with its own timeouts
#   cut     a client whose packets vanish, five times, beside one without nginx
#   gone    a client that is cut off with a quiet stream of trades, which the
#           engine does not ping
#   events  nginx is reloaded, gets a certificate, is restarted, is killed; the
#           engine is restarted and gets another address
#   many    2,000 streams at once
#   cost    what nginx adds to an order, in ten rounds in turns (ways/main.go)
#   gap     how long nginx refuses requests for longer than an engine that was
#           stopped for 3 s, 15 times
#   gap5    the same if nginx asks for the engine's address every 5 s, not 1
set -euo pipefail
mkdir -p "$1"
out=$(realpath "$1")/$2.txt
here=$(realpath "$(dirname "$0")")
tmp=$(mktemp -d)
cd "$tmp"
cp "$here"/../../docs/tls/{compose.yaml,nginx.conf} .
[ "$2" != gap5 ] || sed -i 's/valid=1s/valid=5s/' nginx.conf
(cd "$here" && CGO_ENABLED=0 go build -o "$tmp/hold" ./hold)
compose() { docker compose -p tls-trial "$@" 2> /dev/null; }
finish() {
	docker ps -aq --filter name=tls-trial-x | xargs -r docker rm -f > /dev/null
	compose --profile tools down -v
	rm -rf "$tmp"
}
trap finish EXIT
certificate() {
	mkdir -p certs
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=localhost \
		-addext subjectAltName=DNS:localhost,DNS:nginx -keyout certs/key.pem -out certs/cert.pem 2> /dev/null
	cat certs/cert.pem >> ca.pem # a client trusts each of them
}
certificate
for who in operator 1 2; do compose run --rm keygen "$who" "/keys/$who.key" > /dev/null; done
compose up -d --wait > /dev/null
for who in operator 1 2; do compose cp "engine:/keys/$who.key" "$who.key" > /dev/null; done
up() { curl -sf -m 1 --cacert ca.pem https://localhost/healthz > /dev/null; }
until up; do sleep 0.1; done
say() { echo "$*" | tee -a "$out"; }
opened() { # ACCOUNT: how many of its orders are open
	docker run --rm --network tls-trial_default curlimages/curl:latest -s http://engine:8080/v1/orders -H "Authorization: Bearer $(cat "$1.key")" | grep -o order_id | wc -l || true
}
log() { compose logs --no-log-prefix engine; }
{
	echo "commit: $(git -C "$here" rev-parse HEAD)"
	docker exec tls-trial-nginx-1 nginx -v 2>&1
	uname -srm
} > "$out"

case $2 in
idle)
	# The same file without the lines that set how long a connection may be quiet.
	sed '/proxy_read_timeout/d;/proxy_timeout/d' nginx.conf > defaults.conf
	docker run -d --name tls-trial-x-defaults --network tls-trial_default -p 444:443 -p 9444:9443 \
		-v "$tmp/defaults.conf:/etc/nginx/nginx.conf:ro" -v "$tmp/certs:/certs:ro" nginx:1.30 > /dev/null
	sleep 2
	./hold 1.key ca.pem tls:localhost:443 tls:localhost:9443 16m | sed 's/^/docs\/tls: /' >> "$out" &
	./hold 2.key ca.pem tls:localhost:444 tls:localhost:9444 16m | sed 's/^/timeouts of nginx: /' >> "$out" &
	wait
	cat "$out"
	;;
cut)
	nginx=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' tls-trial-nginx-1)
	for round in 1 2 3 4 5; do
		for way in "1 engine:8080 engine:9000" "2 tls:nginx:443 tls:nginx:9443"; do
			set -- $way
			docker run -d --name "tls-trial-x-$1" --network tls-trial_default -v "$tmp:/t:ro" alpine:3 /t/hold "/t/$1.key" /t/ca.pem "$2" "$3" 1h > /dev/null
		done
		sleep "$((4 + round % 5)).$((RANDOM % 10))" # the engine pings every 5 s
		cut=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
		for who in 1 2; do
			pid=$(docker inspect -f '{{.State.Pid}}' "tls-trial-x-$who")
			nsenter -t "$pid" -n iptables -A OUTPUT -j DROP
			nsenter -t "$pid" -n iptables -A INPUT -j DROP
		done
		sleep 27
		log > engine.log
		say "round $round: $(python3 "$here/cut.py" "$cut" "$nginx" < engine.log)"
		docker rm -f tls-trial-x-1 tls-trial-x-2 > /dev/null
	done
	;;
gone)
	streams() { compose exec -T nginx curl -s http://engine:8080/metrics | grep '^matching_engine_ws_connections' | cut -d' ' -f2; }
	for way in "without engine:8080" "with tls:nginx:443"; do
		set -- $way
		docker run -d --name tls-trial-x-1 --network tls-trial_default -v "$tmp:/t:ro" alpine:3 /t/hold /t/1.key /t/ca.pem "$2" - 1h 1 > /dev/null
		until [ "$(streams)" = 1 ]; do sleep 0.2; done
		pid=$(docker inspect -f '{{.State.Pid}}' tls-trial-x-1)
		nsenter -t "$pid" -n iptables -A OUTPUT -j DROP
		nsenter -t "$pid" -n iptables -A INPUT -j DROP
		begin=$(date +%s)
		until [ "$(streams)" = 0 ] || [ $(($(date +%s) - begin)) -gt 300 ]; do sleep 1; done
		say "$1 nginx: the engine still counts $(streams) of 1 streams after $(($(date +%s) - begin)) s"
		docker rm -f tls-trial-x-1 > /dev/null
	done
	;;
events)
	event() { # NAME COMMAND...
		local name=$1 begin held
		shift
		./hold 1.key ca.pem tls:localhost:443 tls:localhost:9443 20s > held.txt &
		held=$!
		until grep -q '^open' held.txt; do sleep 0.1; done
		sleep 1
		begin=$(date +%s%N)
		"$@" > /dev/null 2>&1
		sleep 0.2
		until up; do sleep 0.05; done
		say "$name: answers again after $((($(date +%s%N) - begin) / 1000000)) ms"
		sleep 3
		say "  orders of the account that are still open: $(opened 1) of 1" # before the client ends
		wait "$held"
		sed '/^open$/d;s/^/  /' held.txt | tee -a "$out"
		curl -s -X POST localhost:8081/v1/operator/cancel -H "Authorization: Bearer $(cat operator.key)" -d '{"account":1}' > /dev/null
	}
	changed() {
		certificate
		docker exec tls-trial-nginx-1 nginx -s reload
	}
	killed() { kill -9 "$(docker inspect -f '{{.State.Pid}}' tls-trial-nginx-1)"; }
	moved() { # the engine gets another address
		compose stop engine
		compose rm -f engine
		docker run -d --name tls-trial-x-address --network tls-trial_default alpine:3 sleep 1h
		compose up -d --wait engine
	}
	event "nginx -s reload" docker exec tls-trial-nginx-1 nginx -s reload
	event "new certificate, nginx -s reload" changed
	say "  the certificate is the new one: $(echo | openssl s_client -connect localhost:443 2> /dev/null | openssl x509 -noout -serial | grep -c "$(openssl x509 -in certs/cert.pem -noout -serial)")"
	event "docker compose restart nginx" compose restart nginx
	event "nginx killed" killed
	event "docker compose restart engine" compose restart engine
	event "a new container of the engine with another address" moved
	;;
cost)
	(cd "$here" && go build -o "$tmp/ways" ./ways)
	address() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "tls-trial-$1-1"; }
	inside() { docker top "tls-trial-$1-1" -o pid | tail -n +2 | paste -sd+; }
	engine=$(address engine) nginx=$(address nginx)
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs" >> "$out"
	./ways -symbol ACME 1.key ca.pem 10 \
		"http,plain,$engine:8080,$(inside engine)" \
		"http,nginx,tls:$nginx:443,$(inside engine)+$(inside nginx)" \
		"http,localhost,tls:127.0.0.1:443,$(inside engine)+$(inside nginx)" \
		"oe,plain,$engine:9000,$(inside engine)" \
		"oe,nginx,tls:$nginx:9443,$(inside engine)+$(inside nginx)" \
		"oe,localhost,tls:127.0.0.1:9443,$(inside engine)+$(inside nginx)" | tee -a "$out"
	;;
gap | gap5)
	for _ in {1..15}; do
		compose stop engine
		sleep 3
		compose start engine
		until curl -sf -m 1 "http://$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' tls-trial-engine-1):8080/healthz" > /dev/null; do sleep 0.02; done
		begin=$(date +%s%N)
		until up; do sleep 0.02; done
		say "$((($(date +%s%N) - begin) / 1000000)) ms"
	done
	;;
many)
	./hold 1.key ca.pem tls:localhost:443 - 20s 2000 | sort | uniq -c | tee -a "$out"
	say "connections that the engine refused: $(log | grep -c 'refusing network connections' || true)"
	;;
esac
