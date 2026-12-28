package testcheck

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"weak"
)

func NoError(t testing.TB, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}

func Error(t testing.TB, err error, what string) {
	if err == nil {
		t.Helper()
		t.Fatalf("%s: got no error", what)
	}
}

func Check(t testing.TB, err error) {
	if err != nil {
		t.Helper()
		t.Error(err)
	}
}

func ErrorIs(t testing.TB, err, target error, what string) {
	if !errors.Is(err, target) {
		t.Helper()
		t.Fatalf("%s: got %v, want %v", what, err, target)
	}
}

func Equal[T comparable](t testing.TB, got, want T, what string) {
	if got != want {
		t.Helper()
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func Await[T any](ctx context.Context, t testing.TB, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatalf("%s: %v", what, context.Cause(ctx))
		panic("unreachable")
	}
}

func Collected[T any](t testing.TB, value weak.Pointer[T], what string) {
	t.Helper()
	for range 100 {
		runtime.GC()
		if value.Value() == nil {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("%s was retained", what)
}
