// Package testcheck reports failures at the test operation that produced them.
package testcheck

import (
	"errors"
	"testing"
)

func NoError(t testing.TB, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}

// Check reports err without stopping the test, so cleanups and goroutines other
// than the test's own can use it.
func Check(t testing.TB, err error) {
	if err != nil {
		t.Helper()
		t.Error(err)
	}
}

func ErrorIs(t testing.TB, err, target error, context string) {
	if !errors.Is(err, target) {
		t.Helper()
		t.Fatalf("%s: got %v, want %v", context, err, target)
	}
}
