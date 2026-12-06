/*
 * Times the calls of boundary/lib.go from a thread that C created and
 * pinned to one vCPU, as the flash1-dev harness calls the adapter from its
 * pinned matcher thread. Each round makes N calls of each kind and prints
 * the mean time of one.
 *
 *   gcc -O2 -I. -o driver driver.c ./boundary.so
 *   ./driver CPU N ROUNDS
 */
#define _GNU_SOURCE
#include <pthread.h>
#include <sched.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>

#include "boundary.h"

static double now_ns(void) {
	struct timespec ts;
	clock_gettime(CLOCK_MONOTONIC, &ts);
	return ts.tv_sec * 1e9 + ts.tv_nsec;
}

int main(int argc, char **argv) {
	if (argc != 4) {
		fprintf(stderr, "usage: %s CPU N ROUNDS\n", argv[0]);
		return 2;
	}
	int cpu = atoi(argv[1]);
	long n = atol(argv[2]);
	int rounds = atoi(argv[3]);
	cpu_set_t set;
	CPU_ZERO(&set);
	CPU_SET(cpu, &set);
	if (pthread_setaffinity_np(pthread_self(), sizeof set, &set) != 0) {
		fprintf(stderr, "pinning to vCPU %d failed\n", cpu);
		return 1;
	}
	Empty(); /* the first call binds this thread to the Go runtime */
	for (int r = 1; r <= rounds; r++) {
		double t0 = now_ns();
		for (long i = 0; i < n; i++)
			Empty();
		double t1 = now_ns();
		for (long i = 0; i < n; i++)
			CallC();
		double t2 = now_ns();
		LoopC(n);
		double t3 = now_ns();
		printf("round %d, %ld calls each: C to Go %.2f ns, C to Go to C %.2f ns, Go to C %.2f ns\n",
		       r, n, (t1 - t0) / n, (t2 - t1) / n, (t3 - t2) / n);
	}
	return 0;
}
