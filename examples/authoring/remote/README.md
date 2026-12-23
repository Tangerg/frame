# Remote text inspector

This plugin runs on a server and counts the bytes and lines of a text. The Host
connects to it over mutual TLS. The plugin imports a label from the Host and adds it
to its report.

| File | Contents |
| --- | --- |
| [contracts.go](contracts.go) | The contracts and the unit of the plugin. |
| [client.go](client.go) | The Host: the provider of the label, the address of the server and the call. |
| [main.go](../../cmd/remote-inspector/main.go) | The command for both sides: certificates, the listener and the input file. |

## Run it

Create certificates that are valid for one day:

```sh
mkdir -m 700 /tmp/frame-remote
cd /tmp/frame-remote
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=demo-ca -keyout ca.key -out ca.crt
for side in server client; do
  openssl req -newkey rsa:2048 -nodes -subj /CN=$side -keyout $side.key -out $side.csr
  printf 'subjectAltName=DNS:worker.local\nextendedKeyUsage=%sAuth\n' $side > $side.ext
  openssl x509 -req -in $side.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 1 \
    -extfile $side.ext -out $side.crt
done
printf 'first\nsecond\n' > input.txt
```

Start the server in the root of this repository:

```sh
go run ./examples/cmd/remote-inspector -mode server \
  -cert /tmp/frame-remote/server.crt -key /tmp/frame-remote/server.key \
  -ca /tmp/frame-remote/ca.crt -allowed-client /tmp/frame-remote/client.crt
```

Run the Host in another terminal:

```sh
go run ./examples/cmd/remote-inspector -mode client \
  -cert /tmp/frame-remote/client.crt -key /tmp/frame-remote/client.key \
  -ca /tmp/frame-remote/ca.crt -input /tmp/frame-remote/input.txt -label my-workspace
```

The report contains the label, 13 bytes, 2 lines and the digest of the text.

- The server accepts only the client with the `-allowed-client` certificate, and one
  session at a time.
- If the Host cannot reach the server, it tries once more with a new plan. It never
  repeats a query that the server may have received.
- The text can have 64 KiB.

Run the tests with
`go test -race ./examples/authoring/remote ./runtime/remote`.
[Remote units](../../../runtime/remote/README.md) explains the parts.
