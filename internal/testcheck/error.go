// Package testcheck reports failures at the test operation that produced them.
package testcheck

import "testing"

func NoError(t testing.TB, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}
