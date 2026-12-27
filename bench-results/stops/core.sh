#!/usr/bin/env bash
# Usage: bench-results/stops/core.sh BEFORE AFTER LINKS OUT
#
# bench-results/amend/core.sh with a fourth case. From a clone of this
# repository with its history: puts the package book of commits BEFORE and
# AFTER into one program, each a second time as same and as parked, links it
# LINKS times with a random layout, and has each apply the flow of
# BenchmarkApply, 65,536 commands, by turns, 48 times. All begin with an empty
# book, but the one of parked holds 100,000 stop orders that the flow does not
# reach. OUT gets a line for each link and spread: the median ns for a command
# of each, and the median of the ratios to before within a turn.
set -euo pipefail
before=$1 after=$2 links=$3 out=$(realpath -m "$4")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mod=github.com/sHyanorn/matching-engine
for c in "before $before" "same $before" "after $after" "parked $after"; do
	read -r name commit <<< "$c"
	mkdir -p "$tmp/$name"
	git archive "$commit" book | tar -x -C "$tmp/$name" --strip-components=1
	rm -rf "$tmp/$name"/*_test.go "$tmp/$name/testdata"
	park=
	if [ "$name" = parked ]; then
		park='for i := range 100_000 {
			side, stop := book.Buy, book.Price(flow.Mid+1_000+i/2%1_000)
			if i%2 == 1 {
				side, stop = book.Sell, book.Price(flow.Mid-1_000-i/2%1_000)
			}
			buf = b.Apply(book.Command{Kind: book.CommandNewOrder, OrderID: book.OrderID(1 + i), Side: side, Type: book.Limit, TIF: book.GTC, Price: stop, Qty: 10, StopPrice: stop}, buf[:0])
		}'
	fi
	cat > "$tmp/run_$name.go" <<-GO
		package main

		import (
			"runtime"
			"time"

			"$mod/internal/flow"
			book "$mod/$name"
		)

		func init() {
			cases["$name"] = func(sd float64) func() time.Duration {
				g := flow.New(1, sd)
				cmds := make([]book.Command, 1<<16)
				for i := range cmds {
					op := g.Next()
					cmds[i] = book.Command{Kind: book.CommandCancel, OrderID: book.OrderID(100_000 + op.Order)}
					if !op.Cancel {
						side := book.Sell
						if op.Buy {
							side = book.Buy
						}
						cmds[i] = book.Command{Kind: book.CommandNewOrder, OrderID: book.OrderID(100_000 + op.Order), Side: side, Type: book.Limit, TIF: book.GTC,
							Price: book.Price(op.Price), Qty: book.Qty(op.Qty)}
					}
				}
				buf := make([]book.Event, 0, 256)
				return func() time.Duration {
					b := book.New()
					$park
					runtime.GC()
					start := time.Now()
					for _, c := range cmds {
						buf = b.Apply(c, buf[:0])
					}
					return time.Since(start)
				}
			}
		}
	GO
done
mkdir -p "$tmp/internal"
git archive "$before" internal/flow | tar -x -C "$tmp"
rm -f "$tmp"/internal/flow/*_test.go
grep '^go ' go.mod | (echo "module $mod"; cat) > "$tmp/go.mod"
cat > "$tmp/main.go" <<'GO'
package main

import (
	"fmt"
	"slices"
	"time"
)

var cases = map[string]func(sd float64) func() time.Duration{}

func median(v []float64) float64 {
	slices.Sort(v)
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

func main() {
	names := []string{"before", "after", "same", "parked"}
	for _, sd := range []float64{5, 50} {
		var run [4]func() time.Duration
		for i, n := range names {
			run[i] = cases[n](sd)
			run[i]()
		}
		var ns, ratio [4][]float64
		for turn := range 48 {
			var took [4]float64
			for k := range names {
				i := (k + turn) % 4
				took[i] = float64(run[i]()) / (1 << 16)
			}
			for i := range names {
				ns[i], ratio[i] = append(ns[i], took[i]), append(ratio[i], took[i]/took[0])
			}
		}
		fmt.Printf("sd=%v before %.1f after %.1f same %.1f parked %.1f after/before %.4f same/before %.4f parked/before %.4f\n",
			sd, median(ns[0]), median(ns[1]), median(ns[2]), median(ns[3]), median(ratio[1]), median(ratio[2]), median(ratio[3]))
	}
}
GO
: > "$out"
for ((l = 1; l <= links; l++)); do
	(cd "$tmp" && go build -ldflags="-randlayout=$l" -o prog .)
	GOMAXPROCS=1 "$tmp/prog" | sed "s/^/link $l /" >> "$out"
done
