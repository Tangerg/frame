package main

import (
	"errors"
	"io"
	"strings"
	"testing"
)

type failingInput struct{ failure error }

func (f failingInput) Read([]byte) (int, error) { return 0, f.failure }

func TestCommandReadingReportsOnlyAFailedRead(t *testing.T) {
	for _, test := range []struct {
		name   string
		input  io.Reader
		events int
	}{
		{"end of input", strings.NewReader("status\n"), 0},
		{"failed read", failingInput{errors.New("terminal detached")}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			commands := make(chan command, 1)
			var reported []event
			readCommands(test.input, commands, make(chan struct{}), func(value event) { reported = append(reported, value) })
			if len(reported) != test.events {
				t.Fatalf("reported %d read failures, want %d: %+v", len(reported), test.events, reported)
			}
			if test.events == 1 && (reported[0].Kind != errorEvent || !strings.Contains(reported[0].Error, "terminal detached")) {
				t.Fatalf("read failure lost its cause: %+v", reported[0])
			}
		})
	}
}
