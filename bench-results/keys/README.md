# The cost of a key lookup (D060)

`account.txt`: `BenchmarkAccount` of `internal/auth`, the lookup each REST
order request and each OE1 Login makes, with 1, 10 and 100 keys configured,
the key found being the last one listed. It ran once, on 2026-12-13, on a
shared 4-vCPU cloud VM that is not one of the measurement machines, so it
gives the order of the cost only: about 0.1 µs with one key, 0.3 µs with
10 and 2.4 µs with 100, growing with the number of keys because every hash
is compared. No allocation.
