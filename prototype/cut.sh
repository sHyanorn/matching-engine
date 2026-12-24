# cut.sh N RATE AFTER ROUNDS [extra]
L=$(cat $W/loopdev); N=$1 R=$2 A=$3 K=$4; shift 4
for k in $(seq $K); do
  mountpoint -q $W/mnt || mount $L $W/mnt
  rm -rf $W/mnt/d $W/state; 
  $W/bin/${CB} -test.run "^TestCut$" -cut-dir $W/mnt/d -cut-mnt $W/mnt -cut-state $W/state -cut-symbols $N -cut-rate $R -cut-after $A "$@" 2>&1 | grep -aE "CUT|FAIL|panic|cut_test" | head -5
  umount $W/mnt && mount $L $W/mnt || echo mountfail
  $W/bin/own -test.run "^TestCutCheck$" -cut-dir $W/mnt/d -cut-state $W/state -cut-symbols $N 2>&1 | grep -aE "CHECK|FAIL|panic" | head -5
done
