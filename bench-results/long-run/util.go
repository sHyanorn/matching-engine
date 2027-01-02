package main

import (
	"bytes"
	"context"
	"io"
	"time"
)

func ctx10() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	time.AfterFunc(10*time.Second, cancel)
	return c
}

func body(b []byte) (io.ReadCloser, int64) {
	return io.NopCloser(bytes.NewReader(b)), int64(len(b))
}
