#!/bin/bash
# piece.sh 050|070 PORT [flags of soak]: one piece of a long run, which goes on
# from the last. Needs WORK (a directory), SOAK (this program) and ENGINE (the engine).
set -u
: "${WORK:?}" "${SOAK:?}" "${ENGINE:?}"
ver=$1 port=$2
shift 2
d=$WORK/night$ver
mkdir -p "$d"
echo "$(date -u +%FT%TZ) piece begins" >> "$d/pieces.txt"
"$SOAK" -dir "$d" -bin "$ENGINE" -ver "$ver" -port "$port" "$@" >> "$d/out.txt" 2>&1
rc=$?
echo "$(date -u +%FT%TZ) piece ended, code $rc" >> "$d/pieces.txt"
tail -n 1 "$d/out.txt"
exit $rc
