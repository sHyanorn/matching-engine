The engine does what v0.7.0 does, with less code. No client has to change anything.

## A smaller download

`go get github.com/sHyanorn/matching-engine/book` and `go install` of the engine download 4.1 MB instead of 21.6 MB. The measurements in `bench-results` are a module of their own now and stay out of it.

## The load generator

`loadgen` no longer has the flags `-ioc` and `-ack-cancel`, and its OE1 report no longer has `series`. Nothing else in it changes. v0.7.0 is the last version that has them.

## Upgrading

The data directory stays as it is: nothing new is written to it, and v0.7.0 opens it again afterwards.
