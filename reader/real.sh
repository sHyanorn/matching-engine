#!/bin/bash
# real.sh ENGINE PORT EXTRASYMBOLS: the unchanged binary; strace makes the fsyncs of the segment being sealed slow and then failing
W=/tmp/claude-0/s/832371444814/scratchpad/w; bin=$1 port=$2
d=$(mktemp -d -p $W/tmp); cd "$d"
$bin keygen -keys keys 1 client.key >/dev/null
{ echo BTC-USD; for i in $(seq $3); do echo "S$i"; done; } > syms
$bin -addr 127.0.0.1:$port -keys keys -symbols-file syms -data data -segment-size 1048576 -allow-self-trade > e.log 2>&1 & e=$!
sleep 1
$W/bin/loadgen -addr 127.0.0.1:$port -key-file client.key -rate 15000 -warmup 0s -duration 11s -out r.json > l.log 2>&1 & l=$!
while :; do s=$(stat -c %s data/BTC-USD.*.seg 2>/dev/null | sort -n | tail -1); [ "${s:-0}" -gt 900000 ] && break; sleep 0.005; done
f=$(ls -S data/BTC-USD.*.seg | head -1)
strace -f -q -p $e --seccomp-bpf -P "$d/$f" -e trace=fsync -e inject=fsync:error=EIO:delay_exit=4000000 -o st.txt 2>st.err & s=$!
for i in $(seq 160); do echo "$(stat -c %s data/BTC-USD.next 2>/dev/null)"; grep -q "log failed" e.log && break; sleep 0.05; done | sort -n | tail -1 > max.txt
wait $l
kill $s 2>/dev/null; wait $s 2>/dev/null
echo "engine says: $(grep -o '"msg":"command log failed[^}]*' e.log | head -1 | cut -c1-200)"
echo "largest .next seen: $(cat max.txt) bytes; now: $(ls -l data | grep BTC | awk '{print $5,$9}' | tr '\n' ';')"
acc=$(curl -s 127.0.0.1:$port/metrics | grep -E '^matching_engine_(commands|requests|orders)[a-z_]*total' | head -5 | tr '\n' ' ')
echo "metrics: $acc"
kill -9 $e; wait $e 2>/dev/null
$bin -addr 127.0.0.1:$port -keys keys -symbols-file syms -data data -segment-size 1048576 -allow-self-trade > e2.log 2>&1 & e=$!
sleep 2; grep -o '"msg":"recovered.*\|"msg":"removed a next.*\|"msg":"named.*' e2.log | cut -c1-220
kill $e; wait $e 2>/dev/null; head -20 l.log
