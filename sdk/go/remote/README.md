# Authenticated remote connections

`remote.Driver` connects each exact installed `host.UnitRef` to its own TCP
endpoint over TLS 1.3 with mutual certificate authentication, running Frame's
bounded [process conversation](../process/WIRE.md): capability identities,
ordered import grants, reverse calls, streaming and command identities. It
neither discovers providers nor launches programs.

The adapter captures its trust stores and certificate bytes; the signer must stay
immutable as `crypto/tls` requires. Clients need an explicit CA pool, server DNS
name and client identity, with no insecure option. The server requires a
verified chain and the exact leaf digest its application approved, so another
certificate from the same CA is not enough.

| Fact | Owner |
| --- | --- |
| Server DNS name, trusted CA, client certificate pin | Application configuration captured by the TLS adapter |
| Release, scope generation, import providers and exports | Original Host Setup |
| Authenticated channel, request IDs and callable handles | Original Frame process peer |
| Callbacks accepted on a connection | Server-side `process.Unit` Lifetime |
| Listener, remote program and other work | The application |
| Command effects and settlement | The business owner |

## Host integration

Register `remote.New(remote.Config{Targets, MaxFrameBytes, PrepareTimeout})` as a
driver and declare units with `remote.Profile`. Each `remote.Target` assigns an
address and credentials to one installation, release digest and unit.
`SetTargets` changes future admissions; retire an instance through the Host to
move it. `distribution.Lease.Install` accepts a remote unit with portable
declarations and a configured target.

Admission is checked before dialing, after TLS and after hello. `PrepareTimeout`
covers dialing, authentication and wire preparation, and import/export names and
digests must agree before author preparation. `MaxFrameBytes` is the host's budget: positive and
within the protocol's 64 MiB ceiling, including the envelope and LF.

A disconnected session retires its Lifetime. Reuse needs a fresh preparation and
connection; saved exports and proxies keep addressing the old peer. There is no
reconnect or replay. `ErrEndpointUnavailable` means TCP failed before
authentication; server verification keeps its `*tls.CertificateVerificationError`;
a refused client pin is `ErrUnauthorized`. A command that lost its response stays
`frame.ErrOutcomeUnknown`, reconciled only through its business owner.

## Serving

Create a `remote.Server` with the server certificate, client CA pool,
`value.Hash(approvedClientCertificate.Raw)` and a positive `HandshakeTimeout`
that bounds only unauthenticated connections. `Server.Serve(ctx, connection,
unit)` owns the connection, authenticates before any author callback and gives
each session its own Lifetime, so `Prepare` builds services bound to that
session's imports. It joins the session's callbacks and resources before
returning. Listeners, capacity and credential rotation stay with the application;
the [text inspection example](../../../examples/authoring/remote/README.md)
serves one connection at a time.

Transport EOF, local release and remote completion are separate facts. Closing
the socket cancels the session and pending calls; accepted frames are consumed
and accepted reverse-call handlers joined before release. Host cleanup covers the
socket and workers, not remote process exit.

## Acceptance

```sh
GOWORK=off go test -race ./sdk/go/remote ./examples/authoring/remote/...
```

The tests use real loopback TCP and mutual TLS: 768 KiB payloads both ways,
archive admission for two targets, credential rotation, oversized refusal, wrong
server names, untrusted or unapproved clients, silent handshakes, revoked scopes,
mismatched declarations, revocation during hello, reverse calls, stale handles
after reconnection, in-flight handlers and the text inspection example.
