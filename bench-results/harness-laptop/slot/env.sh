# me-s6's toolchain: me-s1's GCC 16.2.0, CMake 4.5.1, Go 1.27.4, Boost 1.92.0
# and {fmt} 9.1.0 under ~/me-s1/opt, read only; Go's caches in me-s6.
O=~/me-s1/opt
export PATH=$O/gcc-16.2.0/bin:$O/cmake-4.5.1-linux-x86_64/bin:$O/go/bin:$PATH
export LD_LIBRARY_PATH=$O/gcc-16.2.0/lib64
export CPATH=$O/boost-1.92.0:$O/fmt-9.1.0/include BOOST_ROOT=$O/boost-1.92.0
export CC=gcc CXX=g++
export GOTOOLCHAIN=local GOPATH=~/me-s6/gopath GOCACHE=~/me-s6/gocache
# QUIET that slot.sh wrote lets its own WSL part run; any other QUIET or HEAVY stops the job.
P=/mnt/c/Users/user/Desktop/GitHub-Repos/pm-notes-wt
if [ -e $P/HEAVY ]; then echo "HEAVY exists" >&2; exit 3; fi
if [ -e $P/QUIET ] && ! grep -q '^me-s6 slot.sh' $P/QUIET; then echo "QUIET exists" >&2; exit 3; fi
