# MCP profiles

A host registers MCP capabilities from `github.com/Tangerg/frame/process/mcp`.
Managed stdio uses the child launched by the Runner for the original binding.
The HTTPS driver opens a session at an endpoint supplied by the application.

| MCP operation | Managed stdio | Streamable HTTPS |
| --- | --- | --- |
| Approved tools | `ToolsProfile` with `Tools` | `HTTPToolsProfile` |
| Approved text resources | `TextResourcesProfile` with `TextResources` | `HTTPTextResourcesProfile` |
| Approved prompts | `PromptsProfile` with `Prompts` | `HTTPPromptsProfile` |
| Application-defined methods | `process.Protocol` over `mcp.Transport` | |

## Read one approved prompt

Declare a portable unary query whose `Target` names the exact prompt. The input
schema describes the approved object of string arguments. The negotiated peer
must advertise prompts. The adapter sends one `prompts/get` for the declared
name and validates the returned description and messages against the method's
output schema. The host owns the selection of prompts. Catalog discovery,
list-change events and additional input rounds grant no new calls.

For stdio, register a managed `process.Driver` with `Protocol: mcp.Prompts{}`.
It keeps the original Runner exit and durable handoff semantics. For HTTPS,
register an `mcp.NewHTTP` driver with the matching profile:

```go
driver, err := mcp.NewHTTP(mcp.HTTPConfig{
    Protocol: mcp.Prompts{},
    Targets: []mcp.HTTPTarget{{Unit: approvedUnit, Endpoint: endpoint, Client: authenticatedClient}},
    MaxFrameBytes: 1 << 20,
    PrepareTimeout: 5 * time.Second,
})
```

`approvedUnit` identifies the exact installation, release and unit. Its archive
entry contains only the portable declaration and approved exports. The
application owns the HTTPS URL, TLS trust and authentication. The driver
blocks redirects and bounds JSON bodies and SSE events. The MCP SDK negotiates
the session and processes JSON and SSE responses to the original POST.
Standalone SSE, reconnect and multi-round input are disabled in these profiles.
Host retirement joins the original local session. When the SDK reports that the
session has ended, the Host retires its binding. A new use can then establish
a new session. The remote application owns any remote work and its settlement.

## Read one approved text resource

Select `mcp.TextResources{}` in the managed process or HTTPS driver configuration.
Declare a method with `frame.NewMethod[struct{}, string]`, `Kind: frame.Query`
and an absolute resource URI in `Target`. The negotiated MCP session must declare
resources. The method uses `resources/read` and accepts exactly one
text item with that URI. The caller supplies an empty object. The descriptor
owns the URI and the host keeps authority over the binding.

This profile covers individually approved text resources. Resource catalogs,
templates, subscriptions and multi-round input remain application policies.
An invalid reply preserves an unknown dispatched outcome. The managed runner
owns original child exit for stdio.

## Register a standard tools server

Supply the host's durable store, the existing runner and the source for the approved executable. Register one driver per profile. To run the neutral stdio profile on the same host, register another process driver with its default protocol.

```go
driver, err := process.New(process.Config{
    Store: store, Runner: runner, Source: source,
    CloseTimeout: 5 * time.Second, MaxFrameBytes: 1 << 20,
    Protocol: mcp.Tools{MaxCatalogPages: 16},
})
if err != nil {
    return err
}
if err := host.RegisterDriver(driver); err != nil {
    return err
}
```

For a network peer, set `HTTPConfig.Protocol` to `mcp.Tools` and declare the
unit's profile as `mcp.HTTPToolsProfile`. The same approved tool catalog,
result projection, call identity and output rules apply to each transport.

Publish a portable service contract whose member names match the allowed MCP tool names. Omit `Target` on these members. Preparation rejects an explicit target. Declare its Frame export with profile `mcp.ToolsProfile` on the unit. For example, a unit named `backend` can export `documents`, a service with the single method `lookup`. Only `lookup` becomes callable through that service. Other exports can have their own sets of members. The standard profile takes no Frame imports.

Before launching the child, the adapter combines all requirements for each global
tool name. Shared tools must have one input schema and one output schema across
the members that require structured results. An envelope-result view can coexist with
those members without imposing its envelope schema on the tool. Any query view
requires the shared tool to advertise read-only operation. Conflicting local
declarations fail preparation and identify the contributing exports.

During preparation the adapter reads the catalog up to the configured page limit. Every declared tool must appear exactly once. Its input schema must match the Frame input schema, including the object root. Member input and output schemas use Frame's portable admission rules. Object key order and whitespace do not affect the comparison. A query requires the tool's `readOnlyHint`. Trust in the executable or endpoint belongs to the host. A server can misdescribe its own behavior.

## Call a tool

Borrow the declared export using the host's approved plan and use. Call the service with an object, including `{}` when the tool takes no arguments.

```go
input, err := value.ParseJSON([]byte(`{"id":"invoice-37"}`))
if err != nil {
    return err
}
invocation, err := frame.NewQueryInvocation("lookup", input)
if err != nil {
    return err
}
return framehost.BorrowExport[frame.Service](ctx, use, export, func(ctx context.Context, service frame.Service) error {
    reply, err := service.Invoke(ctx, invocation)
    if err != nil {
        return err
    }
    return consume(reply)
})
```

Commands use `frame.NewCommandInvocation` with the business caller's original
identity. The adapter carries it unchanged in the standard MCP request metadata
at `_meta["io.github.tangerg.frame/commandID"]`; queries omit that entry. This
metadata identifies the invocation. It does not add receipt storage or idempotent
execution to a third-party server. Those guarantees belong to the service's
business contract.

By default the host expects `structuredContent`. The tool must advertise the declared output schema, and its actual return value must validate against it. For an unstructured result, configure the output projection when registering the driver. Declare the Frame output as the MCP result object, with a `content` array and any other fields the consumer needs. This lets applications handle text, images and resource links.

```go
protocol := mcp.Tools{
    MaxCatalogPages: 16,
    Result: func(export framehost.ExportDeclaration, method string) mcp.ToolResult {
        if export.Name == "documents" && method == "preview" {
            return mcp.EnvelopeResult
        }
        return mcp.StructuredResult
    },
}
```

The host freezes this choice before connecting. An MCP `isError` response
produces a `*mcp.ToolError` with the original response content. A missing or
invalid successful reply, additional input request or canceled dispatched call
carries `frame.ErrOutcomeUnknown`. The adapter admits discovery once within its
configured budget. Its sending boundary refuses later `tools/list` requests,
including the SDK's implicit header-mismatch refresh. The original
`HeaderMismatch` remains inspectable alongside `frame.ErrOutcomeUnknown` and
the adapter preserves the original command identity. For stdio, the Runner's
original terminal evidence releases the durable process attempt.

Envelope results and tool errors retain the original response envelope, including
extension fields and exact numbers. The adapter validates the original required
`content` array before returning a result; null or absent content cannot become
an empty successful reply through SDK normalization. The SDK owns request IDs,
dispatch and completion. A per-call wire projection observes the same first
response without generating requests or substituting a later response.

An already cancelled local context is rejected before SDK handoff and retains
only its cancellation cause. Once the SDK owns the request, a cancelled wait
cannot establish whether the peer received it. An explicit ToolError preserves
the tool's reported failure; it does not prove rollback or non-execution.

Canceling a request queued for stdio leaves the active sender and other readers alone. After a request is written, the SDK can notify the peer that the call was canceled. Cancellation while bytes are being written closes the shared stream because the peer may already have received part of a frame. Other in-flight calls on that stream can then lose their replies. The process still requires its original exit proof.

The adapter admits each complete newline-delimited inbound frame within
`MaxFrameBytes`, including its terminator, before the SDK interprets JSON-RPC.
Missing terminators, oversized frames, blank lines and values split across lines
fail the stream. Duplicate object names and malformed Unicode also fail before
the SDK can decode a different value from the original frame. Each line must
contain one complete JSON-RPC object, including during initialization. Top-level
arrays and scalars are rejected before SDK decoding. This single-object profile
prevents legacy batch decoding from retaining requests and unfinished replies
outside the SDK's request owner; arrays inside parameters or results remain
valid. The same budget applies
to each outgoing frame. SDK decoder prefetch cannot move bytes between budgets.

## Connect a custom protocol

A host that defines its own MCP methods, callbacks or receipts implements
`process.Protocol` and keeps its own SDK client. In `Connection.Connect`, wrap
the channel the driver attached with `mcp.NewTransport`, passing the frame
budget the driver gave `Prepare`. The session then has the same inbound and
outbound frame admission and write cancellation as the protocols above.

```go
func (c *connection) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]framehost.ExportValue, error) {
    transport, err := mcp.NewTransport(channel, c.maxFrameBytes)
    if err != nil {
        return nil, err
    }
    session, err := c.client.Connect(ctx, transport, nil)
    if err != nil {
        return nil, err
    }
    c.session = session
    return c.exports(ctx, session)
}
```

Each transport transfers its original stream to one SDK session. Copies share
that transfer. Cancellation before transfer leaves the stream available.
Closing the session closes its attached channel. The driver owns launch and
exit proof, and the host protocol owns its business outcomes.

The tools profiles support unary calls. Applications own
resource browsing, elicitation, Frame streaming methods and reverse imports.
List-change notifications leave the approved binding unchanged. See the
[MCP tools specification](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
and the [executable integration test](tools_test.go).
