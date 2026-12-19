# MCP profiles

A host registers MCP capabilities from `github.com/Tangerg/frame/sdk/go/mcp`.
Managed stdio uses the child the Runner launched for the original binding; the
HTTPS driver opens a session at an endpoint the application supplies.

| MCP operation | Managed stdio | Streamable HTTPS |
| --- | --- | --- |
| `Tools(ToolConfig{...})` | `mcp-tools` | `mcp-http-tools` |
| `TextResources()` | `mcp-text-resources` | `mcp-http-text-resources` |
| `Prompts()` | `mcp-prompts` | `mcp-http-prompts` |
| Application-defined methods | `process.Protocol` over `mcp.Transport` | |

For stdio, register a `managed.Driver` with the profile as its `Protocol`; it
keeps the Runner's exit and durable handoff semantics. For HTTPS, register an
`mcp.NewHTTP` driver and declare the unit with the protocol's `HTTPProfile()`:

```go
driver, err := mcp.NewHTTP(mcp.HTTPConfig{
    Protocol: mcp.Prompts(),
    Targets: []mcp.HTTPTarget{{Unit: approvedUnit, Endpoint: endpoint, Client: authenticatedClient}},
    MaxFrameBytes: 1 << 20,
    PrepareTimeout: 5 * time.Second,
})
```

`approvedUnit` names the exact installation, release and unit; its archive entry
holds only the portable declaration and approved exports. The application owns
the URL, TLS trust and authentication. The driver blocks redirects and bounds
JSON bodies and SSE events; standalone SSE, reconnect and multi-round input are
disabled. When the SDK reports the session ended, the Host retires the binding
and a new Use opens a new session. Remote work and its settlement belong to the
remote application.

## Prompts and text resources

A prompt is a portable unary query whose `Target` names the exact prompt and
whose input schema describes its string arguments. The adapter sends one
`prompts/get` and validates the description and messages against the output
schema. A text resource is a `frame.NewMethod[struct{}, string]` query whose
`Target` is an absolute resource URI; it sends `resources/read` and accepts
exactly one text item with that URI. The negotiated peer must advertise prompts
or resources respectively.

The host owns the selection: catalogs, list-change events, templates,
subscriptions and additional input rounds grant no new calls. An invalid reply
keeps a dispatched outcome unknown.

## Tools

```go
driver, err := managed.New(managed.Config{
    Host: host, Supervisor: supervisor, Source: source,
    CloseTimeout: 5 * time.Second, MaxFrameBytes: 1 << 20,
    Protocol: mcp.Tools(mcp.ToolConfig{MaxCatalogPages: 16}),
})
```

Publish a portable service whose member names are the allowed MCP tool names,
without `Target`, and export it with the protocol's `Profile()`. Only declared members
become callable; the profile takes no Frame imports.

Before launch the adapter combines the requirements for each tool name: shared
tools need one input and one output schema across members requiring structured
results, an envelope-result view imposes no schema, and any query view requires
the tool's `readOnlyHint`. Conflicts fail preparation naming the exports. During
preparation the adapter reads the catalog up to the page limit; every declared
tool must appear once with an input schema equal to the Frame one (key order and
whitespace ignored). Trust in the executable or endpoint belongs to the host.

Call a tool through the borrowed service with an object input (`{}` for none):

```go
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

Commands carry the caller's original ID at
`_meta["io.github.tangerg.frame/commandID"]`. It identifies the invocation; it
adds no receipts or idempotency to a third-party server.

By default the tool must advertise the declared output schema and return a
matching `structuredContent`. Complete replies always require a `content` array,
which can be empty. With protocol 2025-11-25, structured output must be an
object. Protocol 2026-07-28 requires `resultType: "complete"` and permits any
JSON value admitted by the declared output schema, including explicit null.
A malformed reply after dispatch leaves the command outcome unknown.
`ToolConfig.Result` selects `mcp.EnvelopeResult`
per export and method; the Frame output is then the MCP result object with its
`content` array, retaining extension fields and exact numbers. The choice is
frozen before connecting.

```go
protocol := mcp.Tools(mcp.ToolConfig{
    MaxCatalogPages: 16,
    Result: func(export framehost.ExportDeclaration, method string) mcp.ToolResult {
        if export.Name == "documents" && method == "preview" {
            return mcp.EnvelopeResult
        }
        return mcp.StructuredResult
    },
})
```

Outcomes:

- `isError` returns a `*mcp.ToolError` with the original content; it proves
  neither rollback nor non-execution.
- A missing or invalid reply, an input request or a cancelled dispatched call
  carries `frame.ErrOutcomeUnknown`. An envelope requires a `content` array. Neither
  profile converts missing data into an empty success.
- Discovery is admitted once; later `tools/list`, including the SDK's implicit
  header-mismatch refresh, is refused with the original `HeaderMismatch`
  inspectable.
- A context cancelled before SDK handoff keeps only its cause. Cancelling a
  queued stdio request leaves other calls alone; cancelling while bytes are
  written closes the shared stream, which can lose other replies. The process
  still needs its exit proof.

## Frame admission

Each inbound newline-delimited frame must fit `MaxFrameBytes` with its
terminator and contain one complete JSON-RPC object; anything else, including a
batch array, fails the stream before SDK decoding. Outgoing frames share the
budget: a request or notification above it is refused before it is written,
with an error wrapping `ErrNotSent` and `frame.ErrCapacity`, and the session
continues. An oversized response fails the stream, and so does every call still
waiting on it.

## Custom protocols

A host with its own MCP methods, callbacks or receipts implements
`process.Protocol`, keeps its own SDK client and wraps the attached channel with
`mcp.NewTransport` and the frame budget from `Prepare`:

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

A transport transfers its stream to one session. Cancellation before transfer
leaves the stream available. Closing the session closes the channel. Once a
prepared protocol binding attempts initialization, another stream requires a
fresh binding, even when the handshake failed.
Resource browsing, elicitation, streaming methods and reverse imports remain
application policy. See the
[MCP tools specification](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
and the [integration test](tools_test.go).
