package runner

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func writeRequest(writer io.Writer, request controlRequest) error {
	data, err := encodeRequest(request)
	if err != nil {
		return err
	}
	return writeControl(writer, data)
}

func controlLaunchFixture(t *testing.T, arg string) LaunchRequest {
	t.Helper()
	return LaunchRequest{
		AttemptRef: AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"},
		Command:    filepath.Join(t.TempDir(), "program"), ExecutableDigest: value.Hash(nil), Configuration: value.Hash(nil),
		Args: []string{arg}, Env: []string{"SystemRoot=C:\\Windows"},
	}
}

func TestControlRequestLimitIncludesLineFeed(t *testing.T) {
	req := launchControlRequest{controlLaunchFixture(t, "")}
	encoded, err := encodeRequest(req)
	testcheck.NoError(t, err)
	req.Args[0] += strings.Repeat("x", maxControlBytes-len(encoded))
	var wire bytes.Buffer
	if err = writeRequest(&wire, req); err != nil {
		t.Fatal(err)
	}
	got, err := readLine(bufio.NewReader(&wire))
	if err != nil || len(got) != maxControlBytes {
		t.Fatalf("accepted wire size %d: %v", len(got), err)
	}
	req.Args[0] += "x"
	if err = writeRequest(&wire, req); !errors.Is(err, frame.ErrCapacity) || wire.Len() != 0 {
		t.Fatalf("oversized request sent: %d, %v", wire.Len(), err)
	}
}

func TestControlReaderRefusesAnImpossibleLineBeforeTheNextRead(t *testing.T) {
	nextRead := errors.New("unexpected read beyond the control limit")
	input := io.MultiReader(strings.NewReader(strings.Repeat("x", maxControlBytes)), iotest.ErrReader(nextRead))
	if _, err := readLine(bufio.NewReader(input)); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("full control line without space for its terminator: %v", err)
	}
}

func TestRunnerCannotServeAnUnrestrictedNetworkListener(t *testing.T) {
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	defer server.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	testcheck.NoError(t, err)
	defer listener.Close()
	if err = server.Serve(t.Context(), listener); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("unsupported listener: %v", err)
	}
}
