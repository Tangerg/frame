package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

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
	testcheck.NoError(t, writeRequest(&wire, req))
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
	_, err := readLine(bufio.NewReader(input))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "full control line without space for its terminator")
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

func TestInvalidExitReceiptIsRejectedBeforeConnecting(t *testing.T) {
	client, daemon := unavailableControls(t)
	ref := AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}
	for _, state := range []State{Starting, Running, Unknown} {
		receipt := ExitReceipt{AttemptRef: ref, State: state, ProofID: "proof"}
		for _, boundary := range []struct {
			name        string
			acknowledge func(context.Context, ExitReceipt) error
		}{
			{"client", client.AcknowledgeExit},
			{"daemon", daemon.Client().AcknowledgeExit},
		} {
			t.Run(boundary.name+"/"+string(state), func(t *testing.T) {
				testcheck.ErrorIs(t, boundary.acknowledge(t.Context(), receipt), frame.ErrInvalid, "invalid receipt reached an external control effect")
			})
		}
	}
}

func TestInvalidLaunchIsRejectedBeforeStartingDaemon(t *testing.T) {
	_, daemon := unavailableControls(t)
	request := LaunchRequest{AttemptRef: AttemptRef{AttemptID: "attempt", RunnerID: "runner"}}
	result, err := daemon.Client().Launch(t.Context(), request)
	if !errors.Is(err, frame.ErrInvalid) || !result.NotDispatched(request) {
		t.Fatalf("invalid launch reached daemon startup: %+v %v", result, err)
	}
}

func TestOversizedLaunchIsRejectedBeforeStartingDaemon(t *testing.T) {
	client, daemon := unavailableControls(t)
	request := controlLaunchFixture(t, strings.Repeat("x", maxControlBytes))
	for _, launch := range []func(context.Context, LaunchRequest) (LaunchResult, error){client.Launch, daemon.Client().Launch} {
		result, err := launch(t.Context(), request)
		if !errors.Is(err, frame.ErrCapacity) || !result.NotDispatched(request) {
			t.Fatalf("oversized launch reached an external control effect: %v", err)
		}
	}
}

func unavailableControls(t *testing.T) (*Client, *Daemon) {
	t.Helper()
	directory := listenerDirectory(t)
	client, err := NewClient(filepath.Join(directory, "missing.sock"))
	testcheck.NoError(t, err)
	daemon, err := NewDaemon(DaemonConfig{Executable: filepath.Join(directory, "missing-runner"), Directory: directory, StartTimeout: time.Second})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		testcheck.Check(t, daemon.Close(ctx))
	})
	return client, daemon
}

type attemptControls interface {
	Fence(context.Context, uint64) error
	Inspect(context.Context, AttemptRef) (Observation, error)
	CloseAttempt(context.Context, AttemptRef) (Observation, error)
	ProveAbsent(context.Context, AttemptRef) (AbsenceProof, error)
	Attach(context.Context, AttemptRef) (io.ReadWriteCloser, error)
}

func TestInvalidAttemptControlsAreRejectedBeforeConnecting(t *testing.T) {
	client, daemon := unavailableControls(t)
	ref := AttemptRef{AttemptID: "attempt", RunnerID: "runner"}
	for _, endpoint := range []struct {
		name     string
		controls attemptControls
	}{{"client", client}, {"daemon", daemon.Client()}} {
		for _, operation := range []struct {
			name string
			call func(context.Context) error
		}{
			{"fence", func(ctx context.Context) error { return endpoint.controls.Fence(ctx, 0) }},
			{"inspect", func(ctx context.Context) error { _, err := endpoint.controls.Inspect(ctx, AttemptRef{}); return err }},
			{"close", func(ctx context.Context) error { _, err := endpoint.controls.CloseAttempt(ctx, ref); return err }},
			{"absence", func(ctx context.Context) error { _, err := endpoint.controls.ProveAbsent(ctx, ref); return err }},
			{"attach", func(ctx context.Context) error {
				stream, err := endpoint.controls.Attach(ctx, ref)
				if stream != nil {
					_ = stream.Close()
				}
				return err
			}},
		} {
			t.Run(endpoint.name+"/"+operation.name, func(t *testing.T) {
				testcheck.ErrorIs(t, operation.call(t.Context()), frame.ErrInvalid, "invalid attempt control reached an external effect")
			})
		}
	}
}

func TestControlDecoderRejectsInvalidOperationIdentities(t *testing.T) {
	ref := AttemptRef{AttemptID: "attempt", RunnerID: "runner"}
	for _, request := range []controlRequest{
		fenceRequest{}, inspectRequest{}, launchControlRequest{}, closeRequest{ref}, proveAbsentRequest{ref},
		acknowledgeExitRequest{ExitReceipt{AttemptRef: ref, State: NotCreated, ProofID: "proof"}},
		attachControlRequest{ref}, attachStreamRequest{ref},
	} {
		t.Run(string(request.method()), func(t *testing.T) {
			data, err := json.Marshal(controlRequestWire[controlRequest]{Operation: request.method(), Params: request})
			testcheck.NoError(t, err)
			if accepted, err := readRequest(bufio.NewReader(bytes.NewReader(append(data, '\n')))); !errors.Is(err, frame.ErrInvalid) || accepted != nil {
				t.Fatalf("invalid wire identity acquired a control request: %+v %v", accepted, err)
			}
		})
	}
}

func TestClientRejectsExitEvidenceForAnotherAttempt(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	socket := filepath.Join(directory, "socket")
	listener, err := server.Listen(socket)
	testcheck.NoError(t, err)
	defer listener.Close()
	client, err := NewClient(socket)
	testcheck.NoError(t, err)
	ref := AttemptRef{AttemptID: "child", Epoch: 1, RunnerID: "runner"}
	other := ref
	other.Epoch++
	reply := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			if _, err = readRequest(bufio.NewReader(conn)); err == nil {
				err = server.writeReply(conn, Observation{AttemptRef: other, State: NotCreated, ProofID: "exit"}, frame.ErrCapacity)
			}
		}
		reply <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	observed, err := client.CloseAttempt(ctx, ref)
	if !errors.Is(err, ErrUnknown) || errors.Is(err, frame.ErrCapacity) || observed != (Observation{}) {
		t.Fatalf("foreign exit or diagnostic reached the caller: %+v %v", observed, err)
	}
	testcheck.NoError(t, <-reply)
}

func TestControlResponsesRejectMissingNullAndForeignResults(t *testing.T) {
	for _, method := range []controlMethod{methodIdentity, methodFence, methodProveAbsent, methodAcknowledgeExit, methodLaunch, methodInspect, methodClose, methodAttachControl, methodAttachStream} {
		for _, data := range []string{`null`, `{}`, `{"result":null}`, `{"error":null}`, `{"error":""}`, `{"error":"unrecognized"}`, `{"result":null,"error":"unknown"}`, `{"result":true,"identity":null}`, `{"result":true,"error":null}`} {
			if response, err := decodeResponse([]byte(data), method); !errors.Is(err, frame.ErrInvalid) || response != nil {
				t.Fatalf("%s admitted %s: %+v %v", method, data, response, err)
			}
		}
	}
	for _, test := range []struct {
		method controlMethod
		data   string
	}{
		{methodFence, `{"result":{"id":"runner","epoch":1,"fenced":false}}`},
		{methodFence, `{"result":false}`},
		{methodFence, `{"result":true,"error":"unknown"}`},
		{methodIdentity, `{"result":true}`},
		{methodIdentity, `{"result":{"id":"runner","epoch":1,"fenced":false},"error":"unknown"}`},
		{methodLaunch, `{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"future"}}`},
		{methodLaunch, `{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"exited","proofId":"proof"}}`},
		{methodLaunch, `{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"not_created","pid":1,"proofId":"proof"}}`},
		{methodLaunch, `{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"running","pid":1,"proofId":"proof"}}`},
	} {
		if response, err := decodeResponse([]byte(test.data), test.method); !errors.Is(err, frame.ErrInvalid) || response != nil {
			t.Fatalf("%s admitted %s: %+v %v", test.method, test.data, response, err)
		}
	}
}

func TestControlResponsesAdmitOnlyTheRequestedResultVariant(t *testing.T) {
	for _, method := range []controlMethod{methodFence, methodAcknowledgeExit, methodAttachControl, methodAttachStream} {
		response, err := decodeResponse([]byte(`{"result":true}`), method)
		if _, ok := response.(controlAcknowledgment); err != nil || !ok {
			t.Fatalf("%s acknowledgment: %+v %v", method, response, err)
		}
	}
	response, err := decodeResponse([]byte(`{"result":{"id":"runner","epoch":1,"fenced":false}}`), methodIdentity)
	if _, ok := response.(Identity); err != nil || !ok {
		t.Fatalf("identity: %+v %v", response, err)
	}
	response, err = decodeResponse([]byte(`{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"not_created","proofId":"proof"},"error":"capacity"}`), methodLaunch)
	if observation, ok := response.(Observation); !errors.Is(err, frame.ErrCapacity) || !ok || observation.State != NotCreated {
		t.Fatalf("original refusal: %+v %v", response, err)
	}
	response, err = decodeResponse([]byte(`{"result":{"attemptId":"attempt","epoch":1,"runnerId":"runner","state":"exited","pid":1,"exitCode":0,"proofId":"proof"}}`), methodClose)
	if observation, ok := response.(Observation); err != nil || !ok || observation.State != Exited {
		t.Fatalf("original wait: %+v %v", response, err)
	}
	response, err = decodeResponse([]byte(`{"error":"not_found"}`), methodInspect)
	if !errors.Is(err, ErrNotFound) || response != nil {
		t.Fatalf("definitive refusal: %+v %v", response, err)
	}
}

func TestControlRequestsHaveClosedOperationParameters(t *testing.T) {
	ref := AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}
	requests := []struct {
		request  controlRequest
		required []string
	}{
		{identityRequest{}, nil},
		{fenceRequest{Epoch: 1}, []string{"epoch"}},
		{inspectRequest{ref}, []string{"attemptId", "epoch", "runnerId"}},
		{launchControlRequest{LaunchRequest{
			AttemptRef: ref, Command: "/approved/program", ExecutableDigest: value.Hash([]byte("program")),
			Env: []string{}, Configuration: value.Hash([]byte("config")),
		}}, []string{"attemptId", "epoch", "runnerId", "command", "executableDigest", "env", "configuration"}},
		{closeRequest{ref}, []string{"attemptId", "epoch", "runnerId"}},
		{proveAbsentRequest{ref}, []string{"attemptId", "epoch", "runnerId"}},
		{acknowledgeExitRequest{ExitReceipt{AttemptRef: AttemptRef{AttemptID: ref.AttemptID, Epoch: ref.Epoch, RunnerID: ref.RunnerID}, ProofID: "proof", State: NotCreated}}, []string{"attemptId", "epoch", "runnerId", "proofId", "state"}},
		{attachControlRequest{ref}, []string{"attemptId", "epoch", "runnerId"}},
		{attachStreamRequest{ref}, []string{"attemptId", "epoch", "runnerId"}},
	}
	for _, test := range requests {
		t.Run(string(test.request.method()), func(t *testing.T) {
			encoded, err := encodeRequest(test.request)
			testcheck.NoError(t, err)
			decoded, err := readRequest(bufio.NewReader(bytes.NewReader(encoded)))
			if err != nil || !reflect.DeepEqual(decoded, test.request) {
				t.Fatalf("request changed across wire: %+v %v", decoded, err)
			}
			var envelope controlRequestWire[jsontext.Value]
			testcheck.NoError(t, json.Unmarshal(encoded, &envelope))
			for _, field := range append(test.required, "foreign") {
				for _, replacement := range []jsontext.Value{nil, jsontext.Value("null")} {
					if field == "foreign" && replacement == nil {
						continue
					}
					var params map[string]jsontext.Value
					testcheck.NoError(t, json.Unmarshal(envelope.Params, &params))
					delete(params, field)
					if replacement != nil {
						params[field] = replacement
					}
					data, err := json.Marshal(params)
					testcheck.NoError(t, err)
					mutated, err := json.Marshal(controlRequestWire[jsontext.Value]{Operation: envelope.Operation, Params: data})
					testcheck.NoError(t, err)
					if _, err := readRequest(bufio.NewReader(bytes.NewReader(append(mutated, '\n')))); !errors.Is(err, frame.ErrInvalid) {
						t.Fatalf("admitted missing/null/foreign parameter %q in %s: %v", field, mutated, err)
					}
				}
			}
		})
	}
}

func TestControlRequestEnvelopeRequiresExactlyOneKnownVariant(t *testing.T) {
	for _, input := range []string{
		`null`, `{}`, `{"operation":"identity"}`, `{"operation":"identity","params":null}`,
		`{"operation":null,"params":{}}`, `{"operation":"future","params":{}}`,
		`{"operation":"identity","params":{},"launch":{}}`,
		`{"operation":"identity","params":{"launch":{}}}`,
		`{"operation":"inspect","params":{"attemptId":"original"}}`,
		`{"operation":"fence","params":{"epoch":1,"receipt":{}}}`,
		`{"operation":"identity","launch":{"command":"ignored"}}`,
		`{"operation":"fence","epoch":1,"receipt":{"proofId":"ignored"}}`,
	} {
		if _, err := readRequest(bufio.NewReader(strings.NewReader(input + "\n"))); !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("admitted malformed operation %s: %v", input, err)
		}
	}
}

func TestControlResponseEvidenceRequiresEveryNonNullMember(t *testing.T) {
	ref := AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}
	proof, err := ref.absenceProof(2)
	testcheck.NoError(t, err)
	for _, test := range []struct {
		method   controlMethod
		result   controlResult
		required []string
	}{
		{methodIdentity, Identity{ID: "runner", Epoch: 1, Fenced: false}, []string{"id", "epoch", "fenced"}},
		{methodProveAbsent, proof, []string{"attemptId", "epoch", "runnerId", "fenceEpoch", "proofId"}},
		{methodInspect, Observation{AttemptRef: AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}, State: NotCreated, ProofID: "proof"}, []string{"attemptId", "epoch", "runnerId", "state", "proofId"}},
	} {
		data, err := json.Marshal(test.result)
		testcheck.NoError(t, err)
		for _, field := range test.required {
			for _, replacement := range []jsontext.Value{nil, jsontext.Value("null")} {
				var object map[string]jsontext.Value
				testcheck.NoError(t, json.Unmarshal(data, &object))
				delete(object, field)
				if replacement != nil {
					object[field] = replacement
				}
				response, err := json.Marshal(controlResponseWire[map[string]jsontext.Value, string]{Result: object})
				testcheck.NoError(t, err)
				if admitted, err := decodeResponse(response, test.method); admitted != nil || !errors.Is(err, frame.ErrInvalid) {
					t.Fatalf("invented %s evidence %q in %s: %+v %v", test.method, field, response, admitted, err)
				}
			}
		}
	}
}
