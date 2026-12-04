# A remote text inspector

This example exposes one existing Go service over a mutually authenticated TLS
connection. The service counts UTF-8 bytes and lines and returns a SHA-256 digest.
It obtains the report's attribution through one exact reverse import from the
Host. Command outcomes and stale handles are exercised by the
[adapter acceptance tests](../../../process/remote/README.md).

`contracts.go` owns both portable contracts and the server-side Unit.
`client.go` composes the Host, a native attribution provider, the exact remote
release and fixed import, and one application scope. `cmd` binds certificates,
files and TCP to those public APIs. Server preparation creates a fresh closure
over each session's granted import. Closing one client neither stops the
listener nor transfers its old grant to another session.

## Run two real endpoints

Use certificates from your application PKI. For an isolated local demonstration,
the following OpenSSL commands issue a short-lived CA, a server certificate for
`worker.local`, and a client certificate. Keep the resulting private keys local.

```sh
mkdir -p /tmp/frame-remote-example
cd /tmp/frame-remote-example
umask 077
openssl req -x509 -newkey ed25519 -nodes -days 1 -subj /CN=frame-demo-ca -keyout ca.key -out ca.crt -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign
openssl req -new -newkey ed25519 -nodes -subj /CN=worker.local -keyout server.key -out server.csr
openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 1 -out server.crt -extfile /dev/stdin <<'EOF'
subjectAltName=DNS:worker.local
extendedKeyUsage=serverAuth
keyUsage=digitalSignature
EOF
openssl req -new -newkey ed25519 -nodes -subj /CN=frame-demo-client -keyout client.key -out client.csr
openssl x509 -req -in client.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 1 -out client.crt -extfile /dev/stdin <<'EOF'
extendedKeyUsage=clientAuth
keyUsage=digitalSignature
EOF
printf 'first\nsecond\n' > input.txt
```

From the Frame checkout, start the existing service in one terminal:

```sh
go run ./examples/cmd/remote-inspector -mode server -address 127.0.0.1:9443 \
  -cert /tmp/frame-remote-example/server.crt -key /tmp/frame-remote-example/server.key \
  -ca /tmp/frame-remote-example/ca.crt -allowed-client /tmp/frame-remote-example/client.crt
```

In another terminal, run the Host:

```sh
go run ./examples/cmd/remote-inspector -mode client -address 127.0.0.1:9443 \
  -cert /tmp/frame-remote-example/client.crt -key /tmp/frame-remote-example/client.key \
  -ca /tmp/frame-remote-example/ca.crt -server-name worker.local \
  -input /tmp/frame-remote-example/input.txt -label my-workspace
```

The JSON report contains `label: "my-workspace"`, `bytes: 13`, `lines: 2`, and the
digest of the exact file contents. The file reader admits at most 64 KiB; the
underlying Frame wire separately bounds full JSON frames to 1 MiB. The server
requires both a valid client chain and the exact certificate named by
`-allowed-client`. Changing a self-reported name does not grant access.

The server handles one session at a time and gives an unauthenticated peer ten
seconds to complete TLS (`-handshake-timeout`). Ctrl-C closes the listener and cancels
the current session, then waits for that session's original handlers. It never
reports that an external business operation or another process has exited.
The client retries a failed TCP connection once after 100 ms, starting with
a fresh Host plan and admission. Authentication and contract failures return
immediately. Once a Use is admitted, its result belongs to that Use. The
client never reissues an admitted query. Old outcomes and proxies remain
attached to their original session.

## Verify

```sh
GOWORK=off go test -race ./process/remote ./examples/authoring/remote/...
GOWORK=off go build -o /tmp/frame-remote-author ./examples/cmd/remote-inspector
```

`TestAuthoredTextInspectorUsesActualRemoteService` runs these same author and
Host implementations against a real TLS listener, closes the original session,
then opens an independent client with different attribution. The wider adapter
tests cover credential rejection, scope revocation, payload limits, disconnects,
unknown command outcomes, and handlers that have not yet exited.
`TestInspectionReconnectsOnlyBeforeAdmission` verifies the attempt limit,
backoff, cancellation and failure boundaries.
