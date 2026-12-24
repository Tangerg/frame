# MCP

Package `mcp` connects the exports of a unit to the tools, prompts or text
resources of an MCP server. Only what the unit declares becomes callable.

| Protocol | Profile over stdio | Profile over HTTPS |
| --- | --- | --- |
| `Tools(ToolConfig{...})` | `mcp-tools` | `mcp-http-tools` |
| `TextResources()` | `mcp-text-resources` | `mcp-http-text-resources` |
| `Prompts()` | `mcp-prompts` | `mcp-http-prompts` |

The unit declares the profile, exports portable services and has no imports.

A [managed driver](../managed/README.md) starts a server that speaks MCP on its
standard streams:

```go
driver, err := managed.New(managed.Config{
    Host: host, Supervisor: supervisor, Source: source,
    CloseTimeout: 5 * time.Second, MaxFrameBytes: 1 << 20,
    Protocol: mcp.Tools(mcp.ToolConfig{MaxCatalogPages: 16}),
})
```

An HTTPS driver connects to a server that already runs. Each target belongs to
one unit of one release:

```go
driver, err := mcp.NewHTTP(mcp.HTTPConfig{
    Protocol: mcp.Prompts(),
    Targets: []mcp.HTTPTarget{{Unit: approvedUnit, Endpoint: endpoint, Client: authenticatedClient}},
    MaxFrameBytes: 1 << 20,
    PrepareTimeout: 5 * time.Second,
})
```

It follows no redirects and does not reconnect. When a session ends, its instance
retires, and the next use opens a new session.

## Tools

A member calls the tool of the same name, so it must not have a `Target`. During
preparation the driver reads the tool list once, up to `MaxCatalogPages`, and
compares every declared member:

- The input schema is an object and equals the `inputSchema` of the tool.
- The output schema equals the `outputSchema` of the tool.
- The tool of a query has `readOnlyHint`.

The order of keys does not matter. Exports that share a tool must agree on its
schemas.

A member returns `structuredContent`. Before MCP 2026-07-28 this must be an
object. For a tool without structured output, let `ToolConfig.Result` return
`EnvelopeResult`: the member then returns the whole MCP result, its output schema
describes that result, and the tool's `outputSchema` is not compared.

```go
protocol := mcp.Tools(mcp.ToolConfig{
    MaxCatalogPages: 16,
    Result: func(export frame.ExportDeclaration, member string) mcp.ToolResult {
        if export.Name == "documents" && member == "preview" {
            return mcp.EnvelopeResult
        }
        return mcp.StructuredResult
    },
})
```

A command sends its ID in `_meta["io.github.tangerg.frame/commandID"]`. A server
that does not know this key can still perform a repeated command twice.

## Prompts and text resources

Both are unary queries whose `Target` selects what they read. The `Target` of a
prompt is its name, and the input holds its arguments, which are strings. The
`Target` of a resource is its absolute URI, and the method is a
`frame.NewMethod[struct{}, string]`. The server must return exactly one text item
with this URI.

## Failed calls

| Error | Meaning |
| --- | --- |
| `*mcp.ToolError` | The tool reported a failure. It can still have had an effect. |
| `*frame.Refusal` with the code `mcp.NotSentCode` | The request was never sent, because it exceeds the frame limit. |
| `frame.ErrOutcomeUnknown` | The reply was lost, invalid or a request for more input, or the call was cancelled. |

Over stdio, `MaxFrameBytes` limits every line in both directions. An oversized or
malformed line from the server ends the session. So does cancelling a call while
its request is being written, which fails the other calls of the session.

## Other MCP methods

A host that needs other methods, callbacks or its own session policy implements
`transport.Protocol` and connects its SDK client through `mcp.NewTransport`:

```go
func (c *connection) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]frame.ExportValue, error) {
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

One Transport serves one session, and closing the session closes the stream. A
request that exceeds the frame limit fails with `mcp.ErrNotSent`, and the session
goes on. A response that exceeds the limit ends the session.
