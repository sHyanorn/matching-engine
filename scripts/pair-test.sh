#!/usr/bin/env bash
# Runs the start command of scripts/pair.sh as five Pods on this machine,
# against a stand-in for Runpod's API and codeload.github.com, and checks
#
#   - that each Pod deletes itself once, with its key, at its DEADLINE and
#     not before, and that no Pod prints the key;
#   - that the key stays with the self-delete timer: the Pod's start shell
#     holds RUNPOD_API_KEY, and no process below the Pod's pair.sh does;
#   - that the engine key, which every Pod gets as ENGINE_KEY, reaches the
#     Pod's pair.sh, that no process pair.sh starts has it in its
#     environment, and that no Pod prints it;
#   - that the environment text names only the Pod's RUNPOD_POD_ID,
#     RUNPOD_DC_ID and RUNPOD_CPU_COUNT: each Pod also has three canary
#     variables, whose values must appear in no log and no result file,
#     in the full archive or in the log copy;
#   - engine and client: that the engine serves OE1 on port 9000, and
#     that the client's archive, fetched from its port 8000, holds every
#     run's report and has the size and SHA-256 that the log prints;
#   - the log copy, which the client and the pilot print to the log in
#     base64 next to the full archive (scripts/pair.sh, publish): that its
#     marker line is in the log twice, the same line before and after the
#     block, that the block decodes to an archive with the size and SHA-256
#     of the marker, that it extracts and holds the files that a reader of
#     the log needs, that it has no percentile curve and no table of a
#     loadgen report, which the full archive still has, and that it differs
#     from the full archive in nothing else;
#   - the mask: that the full archive holds the Pod's masked copy of its
#     results (scripts/pair.sh, publish; pairrun redact) and that no archive, the
#     one fetched from port 8000 or the one decoded from the log, nor any file
#     extracted from one, holds 127.0.0.2, the address at which the rehearsal's
#     client reaches the engine, which the mask does not exempt;
#   - the client's log, which is not masked: that it holds no line of the
#     tables that loadgen wrote to the Pod's own results, which can quote the
#     engine's address, and does not hold 127.0.0.2;
#   - selftest: that it prints its heartbeat;
#   - a tarball of another commit, and one with an added file: that the
#     start command refuses them and never runs pair.sh.
#
#   scripts/pair-test.sh
#
# With the argument `pilot` it runs the pilot instead (scripts/pair.sh
# supervise and matrix, cmd/pairrun): two Pods on this machine, each on
# half of its CPUs, with the plan's durations and send lag bound
# shortened by PILOT_* variables, and checks that the results come out
# whole, hold the supervisor's environment text, can be fetched from port
# 8000 with no one logged in, and say that they are a rehearsal, that each
# run's report comes with the engine's log, which holds no network address
# but 0.0.0.0 and 127.0.0.1, that each run's record has the difference of the
# CPU counters of both machines and the summary says which could be read,
# that each run whose report has a series has the supervisor's wake meter
# next to it, with its placement and the offset of the two clocks, and the
# worst second of its series, that summary.txt opens with the counters that
# could be read on each machine and ends with a line for every run, and that
# summary.json holds the same as run_details, that the log copy holds the plan,
# the runs and the summary, that the Pod's own results quote 127.0.0.2 in
# runs.jsonl and plan.json, where both archives hold x.x.x.x, and that the key
# stays with the self-delete timer. It takes minutes; the summary of what it
# found, the counters that were readable, the counter line and three lines of
# runs, the wake meter's placement and the number of lines that the archive's
# block takes in the log, are printed. Ports 8000, 8080, 9000 and 9100 must be
# free.
#
# The tarballs hold the working tree. curl reaches the stand-in through a
# .curlrc in CURL_HOME, so the start command runs as it is. Ports 8000,
# 8080 and 9000 must be free. Needs Go at go.mod's version, git, GNU tar,
# openssl and python3.
set -euo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
t=$(mktemp -d)
pids=()
cleanup() {
	local p
	for p in "${pids[@]}"; do
		kill -- "-$p" 2> /dev/null || true
	done
	rm -rf "$t"
}
trap cleanup EXIT
mkdir "$t/www" "$t/tmp" "$t/curl" "$t/export" "$t/objects"

hex() { od -An -tx1 -N"$1" /dev/urandom | tr -d ' \n'; }
key=rpa_$(hex 20)
# The engine key of every Pod, as `engine keygen` writes it.
engkey=$(hex 32)
path=$(hex 16)
commit=$(hex 20) other=$(hex 20) added=$(hex 20)
# Canary variables of each Pod: a name that a filter on KEY, SECRET, TOKEN
# and PASS stops, one that it lets through, and one that only looks harmless.
tokenx=canary-$(hex 12) jwt=canary-$(hex 12) pubip=canary-$(hex 12)
# The address at which a client reaches its engine. The mask leaves 127.0.0.1
# alone, so the rehearsal uses another loopback address, as all of 127/8 is
# loopback on Linux and the engines listen on every address.
peer=127.0.0.2

# The working tree as a tree object, and tarballs of it as codeload serves
# them: a pax global header whose comment is the commit ID, then the files
# under one directory.
# New objects go to a store of the test's own.
export GIT_INDEX_FILE=$t/index GIT_OBJECT_DIRECTORY=$t/objects GIT_ALTERNATE_OBJECT_DIRECTORIES=$repo/.git/objects
tree=$(cd "$repo" && git read-tree HEAD && git add -A && git write-tree)
git -C "$repo" archive --prefix=src/ "$tree" | tar -x -C "$t/export"
unset GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
tarball() { tar --format=pax --pax-option="comment=$1" -czf "$t/www/$2" -C "$t/export" src; }
tarball "$commit" "$commit"
tarball "$commit" "$other"
echo added > "$t/export/src/added"
tarball "$added" "$added"

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj /CN=stand-in \
	-addext "subjectAltName=DNS:api.runpod.io,DNS:codeload.github.com" \
	-keyout "$t/key.pem" -out "$t/cert.pem" 2> /dev/null
KEY=$key setsid python3 -I - "$t" <<-'EOF' &
	import http.server, os, ssl, sys, time
	t = sys.argv[1]
	class Handler(http.server.BaseHTTPRequestHandler):
	    def do_GET(self):
	        prefix = "/sHyanorn/matching-engine/tar.gz/"
	        name = self.path[len(prefix):]
	        if not self.path.startswith(prefix) or not os.path.isfile(os.path.join(t, "www", name)):
	            return self.send_error(404)
	        data = open(os.path.join(t, "www", name), "rb").read()
	        self.send_response(200)
	        self.send_header("Content-Length", str(len(data)))
	        self.end_headers()
	        self.wfile.write(data)
	    def do_DELETE(self):
	        prefix = "/v2/pods/"
	        if not self.path.startswith(prefix):
	            return self.send_error(404)
	        auth = "key" if self.headers.get("Authorization") == "Bearer " + os.environ["KEY"] else "other"
	        with open(os.path.join(t, "deletes"), "a") as f:
	            f.write(f"{self.path[len(prefix):]} {time.time():.3f} {auth}\n")
	        self.send_response(204)
	        self.end_headers()
	    def log_message(self, *args):
	        pass
	srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
	ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
	ctx.load_cert_chain(os.path.join(t, "cert.pem"), os.path.join(t, "key.pem"))
	srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
	with open(os.path.join(t, "port.tmp"), "w") as f:
	    f.write(str(srv.server_address[1]))
	os.rename(os.path.join(t, "port.tmp"), os.path.join(t, "port"))
	srv.serve_forever()
EOF
pids+=($!)
for _ in $(seq 50); do [ -e "$t/port" ] && break; sleep 0.1; done
port=$(cat "$t/port")
cat > "$t/curl/.curlrc" <<-EOF
	connect-to = api.runpod.io:443:127.0.0.1:$port
	connect-to = codeload.github.com:443:127.0.0.1:$port
	cacert = $t/cert.pem
	noproxy = *
EOF

boot=$("$repo/scripts/pair.sh" boot)
go=$(cd "$repo" && go env GOROOT)/bin
now=$(date +%s)
deadline=()
started=()

# pod NAME MODE COMMIT SECONDS [VAR=VALUE...] starts a Pod that deletes
# itself SECONDS from now, with its output in NAME.log.
pod() {
	local name=$1 mode=$2 c=$3 at=$((now + $4)) pin=() a
	shift 4
	deadline+=("$name $at")
	local vars=()
	for a in "$@"; do
		case $a in
		CPUS=*) pin=(taskset -c "${a#CPUS=}") ;;
		*) vars+=("$a") ;;
		esac
	done
	env PATH="$go:$PATH" TMPDIR="$t/tmp" CURL_HOME="$t/curl" MODE="$mode" COMMIT="$c" TREE="$tree" \
		DEADLINE="$at" RUNPOD_POD_ID="$name" RUNPOD_DC_ID=TEST-DC-1 RUNPOD_CPU_COUNT=2 RUNPOD_API_KEY="$key" \
		ENGINE_KEY="$engkey" RUNPOD_TEST_TOKEN_X="$tokenx" RUNPOD_JWT="$jwt" RUNPOD_PUBLIC_IP="$pubip" "${vars[@]}" \
		"${pin[@]}" setsid bash -c "$boot" > "$t/$name.log" 2>&1 &
	pids+=($!)
	started+=("$name=$!")
}

# watch starts a process that notes, until the test ends, each Pod's start
# shell and every process below the Pod's pair.sh in procs.log, one line each:
#
#   NAME PID KIND STATE COMMAND
#
# KIND is start, pair.sh, engine, pairrun, loadgen, serve (bin/pair serve)
# or other. STATE names the variables of RUNPOD_API_KEY and ENGINE_KEY that
# /proc/PID/environ has, joined by +, else is clean, or unreadable. The
# environ of a shell keeps the variables it started with after it unsets
# them. A process keeps its PID when pair.sh executes
# the engine, pairrun or serve, so it is noted under each of its kinds.
watch() {
	setsid python3 -I - "$t" "${started[@]}" <<-'EOF' &
		import os, sys, time
		t = sys.argv[1]
		pods = [a.split("=") for a in sys.argv[2:]]
		def ppid(pid):
		    try:
		        with open(f"/proc/{pid}/stat") as f:
		            return int(f.read().rpartition(")")[2].split()[1])
		    except (OSError, ValueError):
		        return None
		def argv(pid):
		    try:
		        with open(f"/proc/{pid}/cmdline", "rb") as f:
		            return f.read().decode(errors="replace").rstrip("\0").split("\0")
		    except OSError:
		        return None
		def state(pid):
		    try:
		        with open(f"/proc/{pid}/environ", "rb") as f:
		            env = f.read().split(b"\0")
		        held = [k for k in ("RUNPOD_API_KEY", "ENGINE_KEY") if any(v.startswith(k.encode() + b"=") for v in env)]
		        return "+".join(held) or "clean"
		    except (FileNotFoundError, ProcessLookupError):
		        return None
		    except OSError:
		        return "unreadable"
		def kind(args):
		    name = os.path.basename(args[0])
		    if name == "bash" and len(args) > 1 and args[1].endswith("scripts/pair.sh"):
		        return "pair.sh"
		    if name in ("engine", "pairrun", "loadgen"):
		        return name
		    return "serve" if name == "pair" and args[1:2] == ["serve"] else "other"
		noted = set()
		def note(name, pid, as_kind=None):
		    args, st = argv(pid), state(pid)
		    if args is None or st is None:
		        return
		    k = as_kind or kind(args)
		    if (name, pid, k, st) in noted:
		        return
		    noted.add((name, pid, k, st))
		    text = " ".join(args).replace("\n", " ")[:100]
		    with open(os.path.join(t, "procs.log"), "a") as f:
		        f.write(f"{name} {pid} {k} {st} {text}\n")
		roots = {}
		while os.path.isdir(t):
		    kids = {}
		    for e in os.listdir("/proc"):
		        parent = ppid(int(e)) if e.isdigit() else None
		        if parent is not None:
		            kids.setdefault(parent, []).append(int(e))
		    for name, start in pods:
		        note(name, int(start), "start")
		        if name not in roots:
		            for c in kids.get(int(start), []):
		                args = argv(c)
		                if args and kind(args) == "pair.sh":
		                    roots[name] = c
		                    break
		        pending = [roots[name]] if name in roots else []
		        while pending:
		            pid = pending.pop()
		            note(name, pid)
		            pending += kids.get(pid, [])
		    time.sleep(0.2)
	EOF
	pids+=($!)
}
if [ "${1:-}" != pilot ]; then
	# A loadgen report does not quote the address of its engine, so these results
	# have nothing to mask; the pilot's do. The checks that no archive holds the
	# address guard a report that starts to.
	pod engine engine "$commit" 40
	pod client client "$commit" 45 ENGINE_ADDR=$peer:9000 RESULT_PATH="$path" RUNS=2 WARMUP=1s DURATION=2s
	pod selftest selftest "$commit" 10
	pod other selftest "$other" 10
	pod added selftest "$added" 10
	watch
fi

failed=0
check() {
	local what=$1
	shift
	if "$@"; then echo "ok: $what"; else echo "FAIL: $what"; failed=1; fi
}
not() { ! "$@"; }
# deleted NAME AT: the stand-in saw one delete of NAME, with the key, in
# the 5 s from AT.
deleted() {
	awk -v id="$1" -v at="$2" '$1 == id { n++; ok = $2 >= at && $2 < at + 5 && $3 == "key" }
		END { exit !(n == 1 && ok) }' "$t/deletes"
}
# runpod_lines FILE: the RUNPOD_ lines of FILE, sorted, as one line.
runpod_lines() { grep '^RUNPOD_' "$1" | sort | paste -sd ' ' -; }
# envtext FILE POD: the RUNPOD_ lines of FILE are those of POD's allowlist.
envtext() { [ "$(runpod_lines "$1")" = "RUNPOD_CPU_COUNT=2 RUNPOD_DC_ID=TEST-DC-1 RUNPOD_POD_ID=$2" ]; }
# marked FILE LINE: FILE has the size and SHA-256 that the marker LINE, as pair.sh
# prints it ("pair: NAME N bytes, sha256 H"), gives.
marked() {
	local size sum
	read -r _ _ size _ _ sum <<< "$2"
	[ -n "$sum" ] && [ "$(wc -c < "$1")" = "$size" ] && [ "$(sha256sum < "$1" | cut -d ' ' -f 1)" = "$sum" ]
}
# published LOG: the log has the second marker of the log copy, the last line
# that pair.sh prints before it serves the archive.
published() {
	local n
	n=$(grep -sc '^pair: results-log.tgz ' "$1") || true
	[ "${n:-0}" -ge 2 ]
}
# framed LOG: the marker of the log copy is in LOG twice, as the same line, the
# first before the begin line of the base64 block and the second after its end line.
framed() {
	awk '/^pair: results-log.tgz / { n++; if (n == 1) { first = $0; at1 = NR } else { second = $0; at2 = NR } }
		$0 == "-- begin results-log.tgz base64" { begins++; begin = NR }
		$0 == "-- end results-log.tgz base64" { ends++; end = NR }
		END { exit !(n == 2 && first == second && begins == 1 && ends == 1 && at1 < begin && begin < end && end < at2) }' "$1"
}
# narrow LOG: no line of the base64 block in LOG is wider than 76 characters,
# and the block is not empty.
narrow() {
	sed -n '/^-- begin results-log.tgz base64$/,/^-- end results-log.tgz base64$/p' "$1" | sed '1d;$d' |
		awk 'length($0) > 76 { wide = 1 } END { exit wide || !NR }'
}
# holds DIR FILE...: each FILE below DIR is a file that is not empty.
holds() {
	local d=$1 f
	shift
	for f; do
		[ -s "$d/$f" ] || {
			echo "  $f is missing or empty"
			return 1
		}
	done
}
# curves DIR HAVE: DIR holds loadgen reports (.json files that are objects with a
# latency_us object), and, if HAVE is yes, each has a curve in every latency row
# and its table, the .txt file of its name; if HAVE is no, none has either.
curves() {
	python3 -I -c '
import json, os, sys
root, have = sys.argv[1], sys.argv[2] == "yes"
found = 0
for d, _, names in os.walk(root):
    for n in names:
        if not n.endswith(".json"):
            continue
        path = os.path.join(d, n)
        j = json.load(open(path))
        if not (isinstance(j, dict) and isinstance(j.get("latency_us"), dict)):
            continue
        found += 1
        for name, row in j["latency_us"].items():
            assert ("curve" in row) == have, (path, name)
        assert os.path.exists(path[:-5] + ".txt") == have, path
assert found, "no reports"
' "$1" "$2"
}
# nothing_else FULL SLIM: the files of SLIM are those of FULL and log-copy.txt,
# but for the tables of loadgen reports, and those it has are the files of FULL
# but for the reports, which differ.
nothing_else() {
	local f
	[ "$(comm -13 <(cd "$1" && find . -type f | sort) <(cd "$2" && find . -type f | sort))" = ./log-copy.txt ] || return 1
	while read -r f; do
		case $f in
		*.txt) grep -q '"latency_us"' "$1/${f%.txt}.json" ;;
		*) false ;;
		esac || {
			echo "  $f is not in the log copy"
			return 1
		}
	done < <(comm -23 <(cd "$1" && find . -type f | sort) <(cd "$2" && find . -type f | sort))
	while read -r f; do
		cmp -s "$1/$f" "$2/$f" || case $f in
		*.json) grep -q '"latency_us"' "$1/$f" ;;
		*) false ;;
		esac || {
			echo "  $f differs"
			return 1
		}
	done < <(comm -12 <(cd "$1" && find . -type f | sort) <(cd "$2" && find . -type f | sort))
}
# logged FILE LOG: FILE is not empty and each of its lines is a line of LOG.
logged() { [ -s "$1" ] && [ -z "$(grep -vxFf "$2" "$1")" ]; }
reports() {
	[ -s "$t/results/results/env.txt" ] &&
		[ "$(grep -l '"mode": "oe"' "$t"/results/results/run-{1,2}.json | wc -l)" = 2 ]
}
# refused NAME LINE: NAME printed LINE, stopped with status 1, and its
# heartbeat never came.
refused() {
	grep -qx "$2" "$t/$1.log" && grep -qx 'pair: stopped with status 1' "$t/$1.log" &&
		not grep -q '^pair: alive' "$t/$1.log"
}
# seen NAME KIND: procs.log notes a process of KIND in Pod NAME. It waits up
# to 30 s for the note of one that has only just come.
seen() {
	for _ in $(seq 30); do
		awk -v n="$1" -v k="$2" '$1 == n && $3 == k { found = 1 } END { exit !found }' "$t/procs.log" && return 0
		sleep 1
	done
	echo "  $1: no process of kind $2 was seen"
	return 1
}
# keyless NAME KIND...: Pod NAME ran a process of each KIND, no process
# below its pair.sh has RUNPOD_API_KEY in its environment, and none but
# pair.sh itself has ENGINE_KEY, which pair.sh unsets as it starts. It
# prints the processes that have.
keyless() {
	local name=$1 kind
	shift
	for kind; do
		seen "$name" "$kind" || return 1
	done
	! awk -v n="$name" '$1 == n && $3 != "start" && ($4 == "unreadable" || index("+" $4 "+", "+RUNPOD_API_KEY+") ||
		($3 != "pair.sh" && index("+" $4 "+", "+ENGINE_KEY+"))) { print "  " $0; bad = 1 } END { exit !bad }' "$t/procs.log"
}
# held VAR KIND NAME...: a process of kind KIND in each Pod NAME has VAR in
# its environment: the start shell RUNPOD_API_KEY, which the self-delete timer
# needs, and pair.sh ENGINE_KEY. A clean run of keyless is then no sign of a
# key that never reached the Pod.
held() {
	local var=$1 kind=$2 name
	shift 2
	for name; do
		awk -v n="$name" -v k="$kind" -v v="+$var+" '$1 == n && $3 == k && index("+" $4 "+", v) { found = 1 } END { exit !found }' "$t/procs.log" || {
			echo "  $name: no $kind process has $var"
			return 1
		}
	done
}

# podsrc prints the directory that the one Pod with results works in, which
# holds the results as it wrote them and pub/results, their masked copy. The
# start command of each Pod works in a directory of its own below $t/tmp, which
# stays until the test ends.
podsrc() {
	local d=("$t"/tmp/*/src/results)
	[ "${#d[@]}" = 1 ] && [ -d "${d[0]}" ] && dirname "${d[0]}"
}
# in_archive ARCHIVE WORD: the name of a file of ARCHIVE or its content holds WORD.
# Its status is not 0 for an archive that cannot be read, so a check that WORD is
# not there needs one that it is, in the same archive, to be worth anything.
in_archive() { { tar -tzf "$1" && tar -xzOf "$1"; } | grep -aF -- "$2" > /dev/null; }
# printed LOG FILE...: some line of a FILE that is not empty is a line of LOG.
printed() {
	local log=$1
	shift
	grep -qxFf <(grep -hv '^$' "$@") "$log"
}
# quotes WORD FILE...: each FILE holds WORD.
quotes() {
	local w=$1 f
	shift
	for f; do
		grep -qaF -- "$w" "$f" || {
			echo "  $f does not hold $w"
			return 1
		}
	done
}

# publication LOG FILE...: what a Pod published, as its log LOG shows it, with
# the archive fetched from its port 8000 in $t/fetched.tgz. The full archive
# is extracted to $t/results, the log copy to $t/logcopy; FILE..., below
# results/, are the files that the log copy must hold.
publication() {
	local log=$1 full logline src
	shift
	src=$(podsrc) || src=/no-pod-with-results
	full=$(grep '^pair: results.tgz ' "$log" || true)
	logline=$(grep -m 1 '^pair: results-log.tgz ' "$log" || true)
	sed -n '/^-- begin results-log.tgz base64$/,/^-- end results-log.tgz base64$/p' "$log" | sed '1d;$d' |
		base64 -d > "$t/logged.tgz" || true
	mkdir "$t/results" "$t/logcopy"
	tar -xzf "$t/fetched.tgz" -C "$t/results" || true
	tar -xzf "$t/logged.tgz" -C "$t/logcopy" || true
	check "the archive served on port 8000 has the size and SHA-256 that the log prints for it" marked "$t/fetched.tgz" "$full"
	check "the log prints the log copy's marker twice, as one line, before and after the base64 block" framed "$log"
	check "the base64 block is not wider than 76 characters" narrow "$log"
	check "the base64 copy in the log has the size and SHA-256 of the log copy's marker" marked "$t/logged.tgz" "$logline"
	check "the log copy holds $*" holds "$t/logcopy/results" "$@"
	check "no file of the log copy holds a curve" not grep -rqF '"curve"' "$t/logcopy"
	check "the log copy has no curve and no table of any loadgen report" curves "$t/logcopy" no
	check "the full archive still has the curves and the tables" curves "$t/results" yes
	check "the log copy differs from the full archive in loadgen's tables, their curves and log-copy.txt only" \
		nothing_else "$t/results/results" "$t/logcopy/results"
	check "the full archive holds the Pod's masked copy of its results, pub/results, as it is" diff -r "$src/pub/results" "$t/results/results"
	check "the archive served on port 8000 does not hold $peer" not in_archive "$t/fetched.tgz" "$peer"
	check "the log copy decoded from the log does not hold $peer" not in_archive "$t/logged.tgz" "$peer"
	check "no file extracted from either archive holds $peer" not grep -rqaF -- "$peer" "$t/results" "$t/logcopy"
}

# pilot rehearses the pilot's two modes. The plan's durations and send lag
# bound are shortened; nothing else differs from a rented pair but the
# CPUs, which the two Pods share half and half. The result files are kept
# in $PILOT_KEEP when it is set.
pilot() {
	local over=("PILOT_WARMUP=${PILOT_WARMUP:-1s}" "PILOT_DURATION=${PILOT_DURATION:-3s}" "PILOT_LONG=${PILOT_LONG:-5s}" PILOT_MAX_SEND_LAG=20ms DEADLINE_MARGIN=30s)
	pod supervise supervise "$commit" 2400 CPUS=0,1 "${over[@]}"
	pod matrix matrix "$commit" 2400 CPUS=2,3 ENGINE_OE=$peer:9000 ENGINE_HTTP=$peer:8080 ENGINE_CTL=$peer:9100 \
		RESULT_PATH="$path" "${over[@]}"
	watch
	for _ in $(seq 1800); do
		published "$t/matrix.log" && break
		sleep 1
	done
	curl -fsS --noproxy '*' --retry 5 --retry-connrefused -o "$t/fetched.tgz" "http://127.0.0.1:8000/$path/results.tgz" || true
	publication "$t/matrix.log" env.txt engine-env.txt plan.json runs.jsonl loopback.json g2.json summary.json summary.txt log-copy.txt
	local r=$t/results/results
	echo "the publish block, from the full archive's marker to the log copy's last, has" \
		"$(awk '/^pair: results.tgz / { from = NR } /^pair: results-log.tgz / { to = NR } END { print to - from + 1 }' "$t/matrix.log") lines;" \
		"the log has $(wc -l < "$t/matrix.log") lines"
	check "the archive holds the plan, the runs, the loopback run, G2 and the summary" \
		bash -c 'cd "$0" && [ -s env.txt ] && [ -s plan.json ] && [ -s runs.jsonl ] && [ -s loopback.json ] && [ -s g2.json ] && [ -s summary.json ] && [ -s summary.txt ]' "$r"
	check "the archive holds the supervisor's environment text, engine-env.txt" [ -s "$r/engine-env.txt" ]
	check "the supervisor logs the text that it writes to engine-env.txt" logged "$r/engine-env.txt" "$t/supervise.log"
	# A run whose engine could not be started has "" for its report: no loadgen
	# ran, so it has no files.
	check "every line of runs.jsonl is a JSON object and every run that has a report has its two report files" \
		python3 -I -c '
import json, os, sys
r = sys.argv[1]
for line in open(os.path.join(r, "runs.jsonl")):
    run = json.loads(line)
    if run["report"] == "":
        continue
    base = os.path.splitext(os.path.join(r, run["report"]))[0]
    for ext in (".json", ".txt"):
        assert os.path.exists(base + ext), run["report"]
' "$r"
	check "every run that has a report has a non-empty engine log next to it" \
		python3 -I -c '
import json, os, sys
r = sys.argv[1]
for line in open(os.path.join(r, "runs.jsonl")):
    run = json.loads(line)
    if run["report"] == "":
        continue
    log = run["engine_log"]
    assert log == os.path.splitext(run["report"])[0] + ".engine.log", run["report"]
    assert os.path.getsize(os.path.join(r, log)) > 0, log
' "$r"
	# The quota and period are settings, kept apart from the counters.
	check "every run that has a report has the difference of the counters of each machine: each counter read or unreadable, none both" \
		python3 -I -c '
import json, os, sys
r = sys.argv[1]
machine = ["cpu_nr_periods", "cpu_nr_throttled", "cpu_throttled_us", "cpu_quota_us", "cpu_period_us", "psi_cpu_some_us", "steal_ticks"]
process = ["sched_run_ns", "sched_delay_ns", "sched_slices", "sched_tasks"]
runs = 0
for line in open(os.path.join(r, "runs.jsonl")):
    run = json.loads(line)
    if run["report"] == "":
        continue
    runs += 1
    for key, names in (("client_delta", machine), ("engine_delta", machine + process)):
        d = run[key]
        assert isinstance(d, dict), (run["report"], key)
        settings = d.get("settings", {})
        read = set(d.get("values", {})) | set(settings.get("values", {}))
        unread = set(d.get("unreadable", {})) | set(settings.get("unreadable", {}))
        assert not read & unread, (run["report"], key, read & unread)
        missing = [n for n in names if n not in read | unread]
        assert not missing, (run["report"], key, missing)
assert runs, "no run has a report"
' "$r"
	# The REST runs have no series, so nothing to align a wake with.
	check "every run whose report has a series has a wake file of columns of one length, a placement with a CPU and a clock offset with an error under 50 ms, and a run that has none has neither" \
		python3 -I -c '
import json, os, sys
r = sys.argv[1]
aligned = 0
for line in open(os.path.join(r, "runs.jsonl")):
    run = json.loads(line)
    if run["report"] == "":
        continue
    if "series" not in json.load(open(os.path.join(r, run["report"]))):
        assert run["wake"] == "" and run["clock_offset"] is None, run["report"]
        continue
    aligned += 1
    assert run["wake"] == os.path.splitext(run["report"])[0] + ".wake.json", run["report"]
    wake = json.load(open(os.path.join(r, run["wake"])))
    assert len(wake["n"]) == len(wake["p99"]) == len(wake["max"]) > 0, run["wake"]
    assert wake["placement"]["cpu"] >= 0, (run["wake"], wake["placement"])
    assert 0 <= run["clock_offset"]["error_us"] < 50000, (run["wake"], run["clock_offset"])
    assert wake["clock"] == run["clock_offset"], run["wake"]
assert aligned, "no run has a series"
' "$r"
	check "the summary has counters_readable" \
		python3 -I -c '
import json, sys
c = json.load(open(sys.argv[1] + "/summary.json"))["counters_readable"]
assert all(isinstance(c[m][k], list) for m in ("engine", "client") for k in ("readable", "unreadable"))
' "$r"
	check "summary.txt has the counter line right after its title lines, and a Per run section with a line for each run of runs.jsonl, in order" \
		python3 -I -c '
import json, os, re, sys
r = sys.argv[1]
lines = open(os.path.join(r, "summary.txt")).read().splitlines()
i = 0
while lines[i].startswith(("REHEARSAL", "NOT PUBLISHABLE", "Pilot matrix", "Override:", "Supervisor override:")):
    i += 1
assert re.fullmatch("Counters read, engine: .*; client: .*; never readable: engine .*, client .*", lines[i]), lines[i]
runs = [json.loads(line) for line in open(os.path.join(r, "runs.jsonl"))]
start = [k for k, line in enumerate(lines) if line.startswith("Per run: ")]
assert len(start) == 1, start
body = [line for line in lines[start[0] + 1:] if re.match("[0-9]+ ", line)]
assert len(body) == len(runs), (len(body), len(runs))
for line, run in zip(body, runs):
    assert line.split()[0] == "%02d" % run["seq"] and run["config"] in line.split(), line
' "$r"
	# The REST runs have no series, so no worst second. The measured part is
	# taken from the plan, not from the series that is being checked.
	check "summary.json has run_details of one object for each run, and every run whose report has a series has a worst second of a p99 not below the median second's, starting inside the measured part, which run_details repeats" \
		python3 -I -c '
import json, os, sys
r = sys.argv[1]
s = json.load(open(os.path.join(r, "summary.json")))
runs = [json.loads(line) for line in open(os.path.join(r, "runs.jsonl"))]
details = s["run_details"]
assert len(details) == len(runs), (len(details), len(runs))
aligned = 0
for d, run in zip(details, runs):
    assert (d["seq"], d["config"], d["round"], d["valid"]) == (run["seq"], run["config"], run["round"], run["valid"]), run["seq"]
    assert d["worst"] == run["worst"] and d["clock_offset"] == run["clock_offset"], run["seq"]
    if run["report"] == "":
        assert run["worst"] is None, run["seq"]
        continue
    if "series" not in json.load(open(os.path.join(r, run["report"]))):
        assert run["worst"] is None, run["report"]
        continue
    aligned += 1
    w = run["worst"]
    assert w is not None, run["report"]
    assert w["p99"] >= w["median_p99"], (run["report"], w)
    measured = s["params"]["long_s"] if run["round"] == 0 else s["params"]["duration_s"]
    assert 0 <= w["offset_s"] < measured, (run["report"], w["offset_s"], measured)
assert aligned, "no run has a series"
' "$r"
	# The rehearsal talks over loopback only: the route's tests show the
	# redaction, and this shows that no other address reaches the archive.
	check "no engine log holds an IPv4 address other than 0.0.0.0 and 127.0.0.1" \
		python3 -I -c '
import glob, os, re, sys
quad = re.compile(r"(?<![0-9])(?<![0-9]\.)[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}(?![0-9])(?!\.[0-9])")
logs = glob.glob(os.path.join(sys.argv[1], "runs", "*.engine.log"))
assert logs, "no engine logs"
for name in logs:
    for m in quad.finditer(open(name, errors="replace").read()):
        assert m.group(0) in ("0.0.0.0", "127.0.0.1"), (name, m.group(0))
' "$r"
	# The client reaches the engine at $peer, which the mask does not exempt: the
	# Pod's own results quote it as the client wrote them, so there is an address
	# to mask, and the archives hold x.x.x.x in its place. That no archive holds
	# $peer is checked with the publication.
	local src
	src=$(podsrc) || src=/no-pod-with-results
	check "the Pod's own results quote $peer in runs.jsonl and plan.json" quotes "$peer" "$src/results/runs.jsonl" "$src/results/plan.json"
	check "runs.jsonl and plan.json hold x.x.x.x in the full archive and in the log copy" \
		quotes x.x.x.x "$r/runs.jsonl" "$r/plan.json" "$t/logcopy/results/runs.jsonl" "$t/logcopy/results/plan.json"
	check "the archive served on port 8000 holds x.x.x.x" in_archive "$t/fetched.tgz" x.x.x.x
	check "the log copy decoded from the log holds x.x.x.x" in_archive "$t/logged.tgz" x.x.x.x
	check "the summary says that this is a rehearsal and not publishable" \
		python3 -I -c '
import json, sys
s = json.load(open(sys.argv[1] + "/summary.json"))
assert s["rehearsal"] is True and s["publishable"] is False
' "$r"
	check "the control port serves nothing but its routes" \
		bash -c '[ "$(curl -s --noproxy "*" -o /dev/null -w "%{http_code}" http://127.0.0.1:9100/proc/self/environ)" = 404 ] &&
			[ "$(curl -s --noproxy "*" -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:9100/start?config=nope")" = 400 ] &&
			[ "$(curl -s --noproxy "*" -o /dev/null -w "%{http_code}" "http://127.0.0.1:9100/engine-log?start=../x")" = 400 ]'
	check "no response of the control port holds the environment" \
		bash -c '! curl -s --noproxy "*" http://127.0.0.1:9100/host | grep -qE "PATH=|RUNPOD|COMMIT"'
	check "no output holds the key" not grep -rqF "$key" "$t"/*.log "$r" "$t/logcopy"
	check "no output holds the engine key" not grep -rqiF "$engkey" "$t"/*.log "$r" "$t/logcopy"
	check "no output holds the value of a canary variable" not grep -rqF -e "$tokenx" -e "$jwt" -e "$pubip" "$t"/*.log "$r" "$t/logcopy"
	check "env.txt names only the Pod's id, data centre and CPU count" envtext "$r/env.txt" matrix
	check "engine-env.txt names only the Pod's id, data centre and CPU count" envtext "$r/engine-env.txt" supervise
	check "the log copy's env.txt names only the Pod's id, data centre and CPU count" envtext "$t/logcopy/results/env.txt" matrix
	check "the log copy's engine-env.txt names only the Pod's id, data centre and CPU count" envtext "$t/logcopy/results/engine-env.txt" supervise
	check "supervise: pair.sh, pairrun and the engine and loadgen it starts run without RUNPOD_API_KEY, and only pair.sh with ENGINE_KEY" \
		keyless supervise pair.sh pairrun engine loadgen
	check "matrix: pair.sh, pairrun, loadgen and bin/pair serve run without RUNPOD_API_KEY, and only pair.sh with ENGINE_KEY" \
		keyless matrix pair.sh pairrun loadgen serve
	check "the start shell of each Pod holds RUNPOD_API_KEY for its self-delete timer" held RUNPOD_API_KEY start supervise matrix
	check "pair.sh of each Pod receives ENGINE_KEY" held ENGINE_KEY pair.sh supervise matrix
	if [ -n "${PILOT_KEEP:-}" ]; then
		mkdir -p "$PILOT_KEEP" && cp -r "$r"/. "$PILOT_KEEP"/
	fi
	python3 -I -c '
import json, sys
c = json.load(open(sys.argv[1] + "/summary.json"))["counters_readable"]
for m in ("engine", "client"):
    print("counters_readable, %s machine: readable %s; unreadable in all runs %s" % (m, " ".join(c[m]["readable"]) or "none", " ".join(c[m]["unreadable"]) or "none"))
' "$r" || true
	python3 -I -c '
import json, os, sys
r = sys.argv[1]
for line in open(os.path.join(r, "runs.jsonl")):
    run = json.loads(line)
    if run["wake"]:
        print("wake meter placement: " + json.dumps(json.load(open(os.path.join(r, run["wake"])))["placement"]))
        break
' "$r" || true
	python3 -I -c '
import os, sys
lines = open(os.path.join(sys.argv[1], "summary.txt")).read().splitlines()
print(next(line for line in lines if line.startswith("Counters read, engine: ")))
start = next(k for k, line in enumerate(lines) if line.startswith("Per run: "))
body = [line for line in lines[start + 1:] if line[:1].isdigit()]
for line in [body[0]] + [line for line in body if " REST-" in line][:1] + [body[-1]]:
    print(line)
' "$r" || true
	[ -s "$r/summary.txt" ] && cat "$r/summary.txt"
	[ "$failed" = 0 ] || {
		tail -n 20 "$t"/*.log
		exit 1
	}
}
if [ "${1:-}" = pilot ]; then
	pilot
	exit
fi

touch "$t/deletes"
for _ in $(seq 240); do
	published "$t/client.log" && [ "$(date +%s)" -gt $((now + 50)) ] && break
	sleep 1
done
for d in "${deadline[@]}"; do
	read -r name at <<< "$d"
	check "$name deleted itself once, with its key, at its deadline" deleted "$name" "$at"
done
curl -fsS --noproxy '*' --retry 5 --retry-connrefused -o "$t/fetched.tgz" "http://127.0.0.1:8000/$path/results.tgz" || true
check "the engine serves OE1 on port 9000" grep -q '^oe listening on .*:9000$' "$t/engine.log"
publication "$t/client.log" env.txt run-1.json run-2.json log-copy.txt
check "nothing else is served" [ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' http://127.0.0.1:8000/results.tgz)" = 404 ]
check "the archive holds env.txt and every run's report" reports
src=$(podsrc) || src=/no-pod-with-results
check "the Pod's own results hold loadgen's table of each run" holds "$src/results" run-1.txt run-2.txt
check "the client's log holds no line of those tables" not printed "$t/client.log" "$src"/results/run-{1,2}.txt
check "the client's log does not hold $peer" not grep -qF -- "$peer" "$t/client.log"
check "the selftest Pod prints its heartbeat" grep -q '^pair: alive at ' "$t/selftest.log"
check "a tarball of another commit is refused" refused other "pair: tarball of commit $commit"
check "a tarball with an added file is refused" refused added "pair: tree $(sed -n 's/^pair: tree //p' "$t/added.log" | grep -vx "$tree")"
check "no output holds the key" not grep -rqF "$key" "$t"/*.log "$t/results" "$t/logcopy"
check "no output holds the engine key" not grep -rqiF "$engkey" "$t"/*.log "$t/results" "$t/logcopy"
check "no output holds the value of a canary variable" not grep -rqF -e "$tokenx" -e "$jwt" -e "$pubip" "$t"/*.log "$t/results" "$t/logcopy"
check "env.txt names only the Pod's id, data centre and CPU count" envtext "$t/results/results/env.txt" client
check "the log copy's env.txt names only the Pod's id, data centre and CPU count" envtext "$t/logcopy/results/env.txt" client
check "the engine's environment text names only the Pod's id, data centre and CPU count" envtext "$t/engine.log" engine
check "engine: pair.sh and the engine run without RUNPOD_API_KEY, and only pair.sh with ENGINE_KEY" keyless engine pair.sh engine
check "client: pair.sh, loadgen and bin/pair serve run without RUNPOD_API_KEY, and only pair.sh with ENGINE_KEY" keyless client pair.sh loadgen serve
check "selftest: pair.sh runs without RUNPOD_API_KEY" keyless selftest pair.sh
check "the start shell of each Pod holds RUNPOD_API_KEY for its self-delete timer" held RUNPOD_API_KEY start engine client selftest
check "pair.sh of each Pod receives ENGINE_KEY" held ENGINE_KEY pair.sh engine client selftest

[ "$failed" = 0 ] || {
	tail -n 20 "$t"/*.log
	exit 1
}
