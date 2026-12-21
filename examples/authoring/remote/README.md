# A remote text inspector

This example exposes an existing Go service over mutual TLS. It counts UTF-8
bytes and lines, returns a SHA-256 digest and obtains its attribution through one
exact reverse import from the Host. `contracts.go` owns the portable contracts
and server Unit; `client.go` composes the Host, a native attribution provider,
the remote release with its fixed import and one scope; `cmd` binds certificates,
files and TCP. Each server session gets a fresh closure over its own grant.

## Run two real endpoints

Use your application PKI, or for a local demonstration issue a short-lived CA, a
`worker.local` server certificate and a client certificate:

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

The report contains `label: "my-workspace"`, `bytes: 13`, `lines: 2` and the
file digest. The reader admits at most 64 KiB; frames stay within the protocol's 64 MiB ceiling.
The server requires a valid chain and the exact `-allowed-client` certificate.

The server handles one session at a time, gives unauthenticated peers ten seconds
(`-handshake-timeout`) and on Ctrl-C closes the listener, cancels the session and
waits for its handlers. The client retries a failed TCP connection once after
100 ms with a fresh plan; authentication and contract failures return at once,
and an admitted query is never reissued.

## Verify

```sh
GOWORK=off go test -race ./runtime/remote ./examples/authoring/remote/...
GOWORK=off go build -o /tmp/frame-remote-author ./examples/cmd/remote-inspector
```

The tests run this author and Host against a real TLS listener, reconnect with a
different attribution and check the retry limit, backoff and admission boundary;
the [adapter tests](../../../runtime/remote/README.md) cover the rest.
