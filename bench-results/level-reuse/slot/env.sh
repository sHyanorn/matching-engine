# The toolchain of D054 and D055 in WSL: GCC 16.2.0 and Go 1.27.4 built or
# unpacked under ~/me-s1/opt, read only. LD_LIBRARY_PATH as in D055's slot,
# so the harness and the C++ adapters load GCC 16.2.0's libstdc++. Go's
# caches and every file of the slot under ~/me-1c.
O=~/me-s1/opt
export PATH=$O/gcc-16.2.0/bin:$O/go/bin:$PATH
export LD_LIBRARY_PATH=$O/gcc-16.2.0/lib64
export CC=gcc CXX=g++
export GOTOOLCHAIN=local GOPATH=~/me-1c/gopath GOCACHE=~/me-1c/gocache
H=~/me-1c
R=$H/repo # git clone of main at the slot's commit, from a bundle
T=$H/trees # one worktree of R per build of Part B: B, L, D, LD
D=$H/run  # the benchmark's directory, D/bench, as scripts/harness.sh takes it
X=$H/bin  # replay and book test binaries of Parts C and D
