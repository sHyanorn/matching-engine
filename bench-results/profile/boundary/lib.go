//go:build prof

// Command boundary is a shared library that ../driver.c calls to time the
// crossings between C and Go that cmd/harness-adapter makes: Empty is a C to
// Go call that does nothing, CallC a C to Go call that makes one call back
// to an empty C function, as each engine_on_* calls C.push, and LoopC makes
// n calls from Go to that C function. Built with
//
//	go -C bench-results build -tags prof -buildmode=c-shared -o boundary.so ./profile/boundary
package main

/*
static void empty_c(void) {}
*/
import "C"

//export Empty
func Empty() {}

//export CallC
func CallC() { C.empty_c() }

//export LoopC
func LoopC(n C.long) {
	for range int(n) {
		C.empty_c()
	}
}

func main() {}
