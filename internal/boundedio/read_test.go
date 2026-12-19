package boundedio_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
)

func TestReadAllAdmitsTheFullLimitRange(t *testing.T) {
	for _, limit := range []int64{3, 4, math.MaxInt64} {
		data, err := boundedio.ReadAll(strings.NewReader("abc"), 3, limit)
		if err != nil || string(data) != "abc" {
			t.Fatalf("limit %d changed admitted bytes to %q: %v", limit, data, err)
		}
	}
	for _, limit := range []int64{-1, 0, 2} {
		data, err := boundedio.ReadAll(strings.NewReader("abc"), 3, limit)
		if err != boundedio.ErrTooLarge || !errors.Is(err, frame.ErrCapacity) || data != nil {
			t.Fatalf("limit %d admitted %q: %v", limit, data, err)
		}
	}
	if data, err := boundedio.ReadAll(strings.NewReader(""), 0, 0); err != nil || len(data) != 0 {
		t.Fatalf("empty input exceeded its exact limit: %q, %v", data, err)
	}
}

func TestReadAllPreservesReadAndProbeFailures(t *testing.T) {
	cause := errors.New("source read failed")
	for _, limit := range []int64{3, 4} {
		reader := io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(cause))
		data, err := boundedio.ReadAll(reader, 0, limit)
		if err != cause || data != nil {
			t.Fatalf("limit %d returned %q instead of the failure: %v", limit, data, err)
		}
	}
}

func TestReadAllMeasuresTheStreamAfterTheFileChanges(t *testing.T) {
	const limit = 2048
	data := bytes.Repeat([]byte("x"), limit)
	for _, contents := range [][]byte{data[:120], data} {
		got, err := boundedio.ReadAll(bytes.NewReader(contents), 1024, limit)
		if err != nil || !bytes.Equal(got, contents) {
			t.Fatalf("read %d of %d bytes after resize: %v", len(got), len(contents), err)
		}
	}
	failure := errors.New("final read failed")
	for _, probe := range []struct {
		tail io.Reader
		want error
	}{
		{strings.NewReader("!"), boundedio.ErrTooLarge},
		{iotest.ErrReader(failure), failure},
	} {
		reader := io.MultiReader(bytes.NewReader(data), probe.tail)
		if got, err := boundedio.ReadAll(reader, limit, limit); err != probe.want || got != nil {
			t.Fatalf("read %d bytes with %v, want no data and %v", len(got), err, probe.want)
		}
	}
}

func TestCopyKeepsTheProbeOutOfTheDestination(t *testing.T) {
	var output bytes.Buffer
	input := strings.NewReader("abcde")
	written, err := boundedio.Copy(&output, input, 3)
	if err != boundedio.ErrTooLarge || written != 3 || output.String() != "abc" || input.Len() != 1 {
		t.Fatalf("copy wrote %q (%d bytes) with %d input bytes left: %v", output.String(), written, input.Len(), err)
	}
}

func TestReadLinePreservesTheBufferedTail(t *testing.T) {
	first := strings.Repeat("x", 40) + "\r\n"
	reader := bufio.NewReaderSize(strings.NewReader(first+"payload\nunterminated"), 16)
	line, err := boundedio.ReadLine(reader, len(first))
	if err != nil || string(line) != first {
		t.Fatalf("exact fragmented line: %q, %v", line, err)
	}
	next, err := boundedio.ReadLine(reader, len("payload\n"))
	if err != nil || string(next) != "payload\n" || string(line) != first {
		t.Fatalf("buffered tail or original line changed: %q, %q, %v", next, line, err)
	}
	if partial, err := boundedio.ReadLine(reader, 20); err != io.ErrUnexpectedEOF || partial != nil {
		t.Fatalf("unterminated tail: %q, %v", partial, err)
	}
	if empty, err := boundedio.ReadLine(reader, 20); err != io.EOF || empty != nil {
		t.Fatalf("clean end after the tail: %q, %v", empty, err)
	}
}

func TestReadLineReservesTheTerminatorBeforeReadingAgain(t *testing.T) {
	cause := errors.New("unexpected additional read")
	for _, size := range []int{3, 16, 21} {
		input := io.MultiReader(strings.NewReader(strings.Repeat("x", size)), iotest.ErrReader(cause))
		line, err := boundedio.ReadLine(bufio.NewReaderSize(input, 16), size)
		if err != boundedio.ErrTooLarge || line != nil {
			t.Fatalf("unterminated %d-byte budget: %q, %v", size, line, err)
		}
	}
	reader := bufio.NewReader(io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(cause)))
	if line, err := boundedio.ReadLine(reader, 10); err != cause || line != nil {
		t.Fatalf("source failure: %q, %v", line, err)
	}
}
