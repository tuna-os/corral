package main

import (
	"testing"
	"time"
)

func TestFailures_FullTableDoesNotLockOutNewKeys(t *testing.T) {
	f := &failures{}
	for i := 0; i < failureKeys+5; i++ {
		f.fail("k" + time.Duration(i).String())
	}
	if f.blocked("fresh-key") {
		t.Fatal("a new key is refused because the table is full")
	}
	f.fail("fresh-key")
	if len(f.count) > failureKeys {
		t.Fatalf("table grew past its bound: %d", len(f.count))
	}
}
