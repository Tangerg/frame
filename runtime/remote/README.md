# Remote units

Package `remote` connects a unit to a server that already runs. Both ends
authenticate with certificates over TLS 1.3 and speak the
[Frame protocol](../../sdk/go/process/WIRE.md).

## Host

Register `remote.New` as a driver and declare the unit with `remote.Profile`. A
`Target` gives one unit of one release its address and credentials.
`SetTargets` replaces them all. A running instance keeps its endpoint until it
retires.

`PrepareTimeout` limits dialing, authentication and the setup of the unit.
`MaxFrameBytes` limits one message, up to 64 MiB.

The driver never reconnects and never repeats a call. When a connection ends, its
instance retires, and the next use prepares a new one.

| Error | Meaning |
| --- | --- |
| `ErrEndpointUnavailable` | No TCP connection was established. |
| `*tls.CertificateVerificationError` | The server's certificate was refused. |
| `frame.ErrOutcomeUnknown` | A call lost its reply. Only the owner of the operation knows what happened. |

## Server

Create the server with `NewServer` from `sdk/go/remote`. It needs its own
certificate, the client CA pool, a `HandshakeTimeout` and the digest of the one
approved client certificate, `value.Hash(certificate.Raw)`. Another certificate
from the same CA is refused with `ErrUnauthorized`.

`Server.Serve` owns one connection. It authenticates the client before any
callback of the unit runs, prepares the unit for this connection alone and
returns after every handler has finished. The application owns the listener, the
number of connections and the renewal of certificates.

The client learns only that the outcome of a failed call is unknown. Set the `Log` of
the unit to get the cause.

The end of a connection does not prove that the remote program has stopped.

The [text inspection example](../../examples/authoring/remote/README.md) contains
both ends.
