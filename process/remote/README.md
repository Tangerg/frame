# Authenticated remote connections

`remote.Driver` connects each configured exact installed `host.UnitRef` to its
own TCP endpoint using TLS 1.3 and mutual certificate authentication. It uses Frame's
existing bounded [process conversation](../../sdk/go/process/WIRE.md), including exact
capability identities, ordered import grants, reverse calls, streaming and
original command identities. It does not discover providers or launch a remote
program.

The adapter captures its trust stores and certificate bytes. The private signer
must remain immutable, as required by `crypto/tls`. Client configuration requires
an explicit CA pool, expected server DNS name, and a client identity; there is no
insecure verification option. The server requires a verified client certificate
chain and the exact leaf certificate digest approved by its application.
Possession of another certificate from that CA does not authorize this service.

Authentication and Host approval have different owners:

| Fact | Owner |
| --- | --- |
| Expected server DNS name, trusted CA, client certificate pin | Application configuration captured by the TLS adapter |
| Installed release, scope generation, original import providers and exports | Original Host Setup |
| Authenticated channel after transfer, protocol request IDs and callable handles | Original Frame process peer |
| Service callbacks accepted on this connection | Server-side `process.Unit` Lifetime |
| Listener, remote program and work outside that Lifetime | Application that owns them |
| Command effects and durable settlement | Original business owner |

## Host integration

Register one `remote.New(remote.Config{Targets, MaxFrameBytes, PrepareTimeout})`
as a Host driver and use `remote.Profile` in your declarations. Each
`remote.Target` assigns an address and credentials to one exact installation,
release digest and unit. Use `SetTargets` to replace the configuration for
future admissions. Retire an existing instance through the Host when you want
its successor to use the new configuration.

`distribution.Lease.Install` accepts a remote unit with portable declarations
and a configured exact target. Supply endpoint credentials in the application.
The archive contains the declarations and may be verified independently.

The Host selects providers and supplies the original Setup. The process
conversation validates portable contracts and frame limits and checks current
admission before dialing, after TLS authentication, and again after hello and
before prepare. `PrepareTimeout` covers dialing, authentication and wire
preparation. Activation and calls use their own contexts. Complete import/export names
and contract digests must agree before author preparation runs. Host admission
also revalidates preparation before activation and publication.

No target lookup occurs inside an active session. A disconnected session
retires its original Lifetime. Reusing the declaration later requires a fresh
Host preparation and TLS connection, with fresh grants and request state. A
saved export or reverse-import proxy continues to address its original peer;
it can never attach to the new one. There is no automatic reconnect or replay.

`ErrEndpointUnavailable` identifies a TCP connection failure before authentication
and Frame dispatch. Server certificate verification keeps its original
`*tls.CertificateVerificationError`. The server reports a client pin refusal as
`ErrUnauthorized`. A failed hello after the handshake retains its own cause.
An application may schedule a fresh acquisition after a connection failure.
Observe the original command's receipt independently of any successor session.

`MaxFrameBytes` must be positive. The process protocol validates its published
upper bound before any connection is acquired. The current bound is 1 MiB,
including the JSON envelope and terminating LF, rather than 1 MiB of arbitrary
raw input. Payload expansion and nested reverse calls consume those same
protocol limits. Oversized requests are refused before handler dispatch.

## Existing remote service

Create a `remote.Server` with the server certificate, client CA pool,
`value.Hash(approvedClientCertificate.Raw)`, and a positive `HandshakeTimeout`.
That deadline bounds unauthenticated connections; it is cancelled after the
handshake and does not impose a TTL on the accepted session. The application accepts a TCP
connection and calls `Server.Serve(ctx, connection, unit)`. Serve owns and closes
that connection, completes authentication before any author callback, and uses
a separate structured Lifetime for each session. Each `process.Unit.Prepare`
should construct services bound to that session's exact imports. Shared
business objects keep their own application lifetime; a connection cannot
settle or destroy them.

The application chooses listener capacity, authentication deadlines and how many
sessions may coexist. The [text inspection example](../../examples/authoring/remote/README.md)
uses one connection at a time and waits for its original handlers before
accepting a successor. `Serve` does not start listeners, rotate credentials,
schedule nodes, or transfer a remote execution lease.

## Disconnection and cleanup

Transport EOF, local session release, and remote work completion are separate
observations. Closing the socket cancels the local session and pending calls.
The process conversation consumes accepted frames before reporting EOF and
joins every accepted local reverse-call handler before releasing its resource.
A handler that ignores cancellation retains the resource until it returns.

On the server, `Serve` joins its original session's callbacks and resources
before returning. A lost connection alone cannot prove that return occurred.
Host cleanup covers its local socket and protocol workers; it provides no
Runner receipt, remote process exit claim or proof about unrelated OS work.

An outbound command that entered the request queue and then lost its response
remains `frame.ErrOutcomeUnknown`. Server-side cancellation, a new authenticated
connection, or a late completion cannot change that old result or authorize
replay. Reconcile through the original business operation identity and owner.

## Acceptance

```sh
GOWORK=off go test -race ./process/remote ./examples/authoring/remote/...
```

The tests use real loopback TCP and mutually authenticated TLS. They cover a
768 KiB payload in both directions followed by a small call on the same
connection, archive admission for two targets and independent credential
rotation. They cover oversized pre-dispatch refusal, wrong server name, untrusted or
unapproved client certificate, bounded silent handshakes, revoked scope, and mismatched declaration;
revocation during slow authenticated hello, reverse calls, preserved outcomes
and stale handles across explicit reconnection, original in-flight handlers on
both sides, and the actual text
inspection author and Host code. They require no Unix socket or remote launch
authority.
