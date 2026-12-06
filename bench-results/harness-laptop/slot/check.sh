# check_pass LOAD CPU POWER exits 0 only if WSL's 1-minute load average is
# a number below 0.5, Windows' mean CPU over 60 s a number below 10 and the
# mains power reading True (D053). A value that is missing or not a number
# fails: a check that measured nothing has not passed.
check_pass() {
	local num='^[0-9]+(\.[0-9]+)?$'
	[[ $1 =~ $num ]] && [[ $2 =~ $num ]] && [ "$3" = True ] &&
		awk -v l="$1" -v c="$2" 'BEGIN { exit !(l < 0.5 && c < 10) }'
}
