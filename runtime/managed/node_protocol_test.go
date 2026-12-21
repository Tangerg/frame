//go:build frame_interop

package managed_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
)

// Replay the same frames through both public servers. A refusal must leave
// the session able to accept exactly the same subsequent operations.
func TestNodeProcessMatchesGoAdmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	descriptor, err := os.ReadFile("../../scripts/testdata/duplex.json")
	testcheck.NoError(t, err)
	service, err := frame.ParseCapability(descriptor)
	testcheck.NoError(t, err)
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	served := make(chan error, 1)
	go func() {
		served <- process.Serve(ctx, server, process.Unit{
			ID: "worker", Imports: map[string]frame.Capability{"providers": service},
			Prepare: func(context.Context, process.Setup) (process.Prepared, error) { return process.Prepared{}, nil },
		})
	}()

	node := exec.CommandContext(ctx, "node", "--input-type=module", "-e", `
import { Capability, collection, serve } from "@frame/sdk/node";
import descriptor from "../../scripts/testdata/duplex.json" with {type: "json"};
await serve({
  id: "worker", imports: {providers: collection(new Capability(descriptor))}, exports: {},
  setup() { return {}; }
});
`)
	node.Stderr = os.Stderr
	input, err := node.StdinPipe()
	testcheck.NoError(t, err)
	output, err := node.StdoutPipe()
	testcheck.NoError(t, err)
	testcheck.NoError(t, node.Start())
	defer func() {
		_ = input.Close()
		testcheck.Check(t, node.Wait())
	}()

	goReplies := jsontext.NewDecoder(client)
	nodeReplies := jsontext.NewDecoder(output)
	type reply struct {
		ID     string     `json:"id"`
		Result value.JSON `json:"result"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	profile := duplex.CurrentWireProfile()
	methods := profile.Wire.Methods
	hello := func(limit any) any { return map[string]any{"protocol": profile.Protocol, "maxFrameBytes": limit} }
	contract, err := frame.NewPortableContract[frame.Service]("1", service)
	testcheck.NoError(t, err)
	source := frame.UnitRef{ReleaseRef: frame.ReleaseRef{
		InstallationID: "example", Release: value.Hash(descriptor),
	}, UnitID: "provider"}.Export("upstream", contract.Ref())
	prepare := func(offers any) any { return map[string]any{"imports": map[string]any{"providers": offers}} }
	grant := prepare([]any{map[string]any{"handle": "bound", "source": source}})
	for index, request := range []struct {
		method string
		params any
	}{
		{methods.Hello, map[string]any{"protocol": "", "maxFrameBytes": profile.Wire.MaxFrameBytes}},
		{methods.Hello, map[string]any{"protocol": "broken", "maxFrameBytes": profile.Wire.MaxFrameBytes}},
		{methods.Hello, hello(uint64(math.MaxInt64) + 1)},
		{methods.Hello, hello(0)},
		{methods.Hello, hello(1.5)},
		{methods.Hello, hello(int64(math.MaxInt64))},
		{methods.Hello, hello(profile.Wire.MaxFrameBytes)},
		{methods.Activate, struct{}{}},
		{methods.Chunk, map[string]any{"stream": "missing", "value": true}},
		{methods.Prepare, prepare([]any{map[string]any{"handle": "bound", "source": nil}})},
		{methods.Prepare, map[string]any{"imports": map[string]any{"other": []any{}}}},
		{methods.Prepare, grant},
		{methods.Prepare, grant},
		{methods.Activate, struct{}{}},
		{methods.Activate, struct{}{}},
		{methods.Close, struct{}{}},
		{methods.Activate, struct{}{}},
	} {
		id := strconv.Itoa(index + 1)
		data, err := json.Marshal(map[string]any{"id": id, "method": request.method, "params": request.params})
		testcheck.NoError(t, err)
		exchange := func(dst io.Writer, replies *jsontext.Decoder) reply {
			t.Helper()
			_, err := fmt.Fprintf(dst, "%s\n", data)
			testcheck.NoError(t, err)
			var r reply
			testcheck.NoError(t, json.UnmarshalDecode(replies, &r))
			if r.ID != id {
				t.Fatalf("reply %q for request %q", r.ID, id)
			}
			return r
		}
		want := exchange(client, goReplies)
		got := exchange(input, nodeReplies)
		if got != want {
			t.Fatalf("frame %s: Node returned %+v, Go returned %+v", data, got, want)
		}
	}
	testcheck.NoError(t, client.Close())
	testcheck.NoError(t, <-served)
}
