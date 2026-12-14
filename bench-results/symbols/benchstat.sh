# bash bench-results/symbols/benchstat.sh DIR > DIR/benchstat.txt
# compares each pair of adjacent symbol counts of D069, for each level, with
# benchstat golang.org/x/perf v0.0.0-20261009192801-be2c69fb417e, in its CSV
# form: the lower count is the base. summary.py reads the result.
set -euo pipefail
d=$1
counts=(1 10 100 1000 3000 10000)
bs() { go run golang.org/x/perf/cmd/benchstat@v0.0.0-20261009192801-be2c69fb417e "$@"; }
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
for level in book engine; do
	cat "$d/$level/uniform.txt" "$d/$level/zipf.txt" > "$tmp"
	for ((i = 1; i < ${#counts[@]}; i++)); do
		a=${counts[$((i - 1))]} b=${counts[$i]}
		echo "== $level $a $b"
		bs -format csv -col /S@num -row /dist -filter "/S:($a OR $b)" "$tmp" 2>&1
	done
done
