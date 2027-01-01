#!/usr/bin/env bash
# Usage: bench-results/stops/cause.sh BEFORE AFTER ROUNDS OUT
#
# From a clone of this repository with its history: looks for the cause of what
# run.sh found, with the same benchmarks of the engine and six cases by turns,
# once in a round, each linked anew with a random layout:
#   before, after   as in run.sh
#   wide            before, with 8 bytes more in a request to the symbol's
#                   goroutine, which are 136 as in after
#   narrow          after, with 8 bytes less in it, which are 128 as in before
#   parked          after with 100,000 stop orders beside the load
#   resting         before with 100,000 limit orders that rest at the same
#                   prices, where the load does not come
# OUT gets a line for each round, case, way to run and benchmark. The ways are
# four CPUs, one CPU, and one CPU without the garbage collector (nogc).
set -euo pipefail
before=$1 after=$2 rounds=$3 out=$(realpath -m "$4")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
tree() { # CASE COMMIT
	mkdir "$tmp/$1"
	git archive "$2" | tar -x -C "$tmp/$1"
}
swap() { # CASE FILE FROM TO
	grep -q "$3" "$tmp/$1/internal/engine/$2"
	sed -i "s/$3/$4/" "$tmp/$1/internal/engine/$2"
}
held() { # CASE FIELDS OF THE ORDER, STATE
	cat > "$tmp/$1/internal/engine/held_bench_test.go" <<-GO
		package engine_test

		import (
			"context"
			"testing"

			"github.com/sHyanorn/matching-engine/book"
			"github.com/sHyanorn/matching-engine/internal/engine"
			"github.com/sHyanorn/matching-engine/internal/flow"
		)

		func heldEngine(b *testing.B) *engine.Engine {
			e := benchEngine(b)
			for i := range 100_000 {
				above, below := book.Price(flow.Mid+1_000+i/2%1_000), book.Price(flow.Mid-1_000-i/2%1_000)
				r, err := e.PlaceOrder(context.Background(), engine.NewOrder{Symbol: benchSymbol, Type: book.Limit, TIF: book.GTC, Qty: 10, $2})
				if err != nil || r.Status.State != engine.$3 {
					b.Fatal(r, err)
				}
			}
			return e
		}

		func pick[T any](first bool, a, b T) T {
			if first {
				return a
			}
			return b
		}
	GO
	swap "$1" place_bench_test.go 'e := benchEngine(b)' 'e := heldEngine(b)'
}
tree before "$before"
tree wide "$before"
swap wide market.go '^	tag      uint64$' '	tag      uint64; _ uint64'
tree after "$after"
tree narrow "$after"
swap narrow market.go '^	kind     reqKind$' '	kind     reqKind; amend uint16'
swap narrow market.go '^	amend    uint32 .*' ''
swap narrow market.go 'r\.clientID, r\.amend}' 'r.clientID, uint32(r.amend)}'
swap narrow market.go 'r\.account, r\.amend)' 'r.account, uint32(r.amend))'
swap narrow engine.go 'amend: a\.Number}' 'amend: uint16(a.Number)}'
swap narrow submit.go 'amend: a\.Number,' 'amend: uint16(a.Number),'
tree parked "$after"
held parked 'Side: pick(i%2 == 0, book.Buy, book.Sell), Price: pick(i%2 == 0, above, below), StopPrice: pick(i%2 == 0, above, below)' StateParked
tree resting "$before"
held resting 'Side: pick(i%2 == 0, book.Sell, book.Buy), Price: pick(i%2 == 0, above, below)' StateOpen

for c in "before 128" "after 136" "wide 136" "narrow 128"; do # or it does not compile
	read -r name size <<< "$c"
	printf 'package engine\n\nimport "unsafe"\n\nvar _ [%s]struct{} = [unsafe.Sizeof(request{})]struct{}{}\n' "$size" > "$tmp/$name/internal/engine/size_test.go"
done

cases=(before after wide narrow parked resting)
: > "$out"
for ((r = 1; r <= rounds; r++)); do
	for c in "${cases[@]}"; do
		(cd "$tmp/$c" && go test -c -ldflags="-randlayout=$r" -o "$tmp/$c.test" ./internal/engine)
	done
	sleep 3 # the disk still writes what was linked
	for ((i = 0; i < 6; i++)); do
		c=${cases[(i + r) % 6]}
		for way in "four 4 100" "one 1 100" "nogc 1 off"; do
			read -r name cpus gc <<< "$way"
			GOGC=$gc "$tmp/$c.test" -test.run '^$' -test.bench '^(BenchmarkPlaceOrder|BenchmarkRestAndCancel)$' -test.benchtime 100000x -test.cpu "$cpus" |
				sed -n "s/^Benchmark/$r $c $name &/p" >> "$out"
		done
	done
done
