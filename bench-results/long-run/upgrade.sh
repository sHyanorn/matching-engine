#!/bin/bash
# upgrade.sh FROM TO PORT [flags of soak]: copies the directory FROM of a finished
# piece of 0.5.0 to TO, goes on there with 0.7.0, and then checks that 0.5.0 refuses
# the upgraded data and leaves it as it is. Needs SOAK, OLD and NEW (the engines).
set -eu
: "${SOAK:?}" "${OLD:?}" "${NEW:?}"
from=$1 to=$2 port=$3
shift 3
mkdir "$to" "$to/journal"
cp -a "$from/state.gob" "$from/data" "$from/trades" "$from/keys" "$to/"
last=$(ls "$from/journal" | tail -n 1)
cp -a "$from/journal/$last" "$to/journal/"
"$SOAK" -dir "$to" -bin "$NEW" -ver 070 -port "$port" "$@"

sums() { (cd "$1" && find . -type f -exec sha256sum {} + | sort); }
cp -a "$to/data" "$to/data-for-old"
symbols=$(seq -s, -f 'SYM%02g' 0 19)
before=$(sums "$to/data-for-old")
if timeout 60 "$OLD" -keys "$to/keys/keys" -data "$to/data-for-old" -addr "127.0.0.1:$port" -symbols "$symbols"; then
	echo "the old engine ended without an error" >&2
	exit 1
elif [ $? -eq 124 ]; then
	echo "the old engine started on the upgraded data" >&2
	exit 1
fi
[ "$before" = "$(sums "$to/data-for-old")" ] || { echo "the old engine changed the data" >&2; exit 1; }
echo "the old engine refuses the upgraded data and leaves it as it is"
