# Authoring adoption and verification

This is the implementation map for the seven Frame/Rutis adoption work packages.
It names the public path and the original owner of each fact. Verification lives
with those owners and runs against actual callers and packaged artifacts.

## Work packages

| Package | Delivered path | Fact owner | Focused verification |
| --- | --- | --- | --- |
| W01: explain one failed plan | `host.ImportFailure` exposes the original consumer, import and candidates through Go accessors, text and JSON. | The original Host declaration resolver captures the rejected choice once. | `go test -race ./host`; `python3 scripts/go-consumer.py` |
| W02: independent author | The installed `frame new` embeds the native implementation and creates an independent project with its original acceptance tests. | The native example owns the source; the module consumer qualifies the packaged command. | `go test ./examples/authoring/native`; `python3 scripts/go-consumer.py` |
| W03: precise inspection | `frame inspect` and `frame verify` distinguish verified archive integrity from unassessed Host binding, profile support and execution authority. | Distribution validates content; the CLI renders that result. | `go test ./cmd/frame ./distribution` |
| W04: controlled development reload | `framedev` isolates builds, updates against the expected installation, joins the retired Realm and queries the replacement. | The application owns the reload; the Host owns the installation; the Runtime and process own their respective exit evidence. | `make test-dev`; `go test -race ./cmd/framedev` |
| W05: managed timer | The native author example runs fixed-delay polling in its original Lifetime with no overlapping callbacks. | Lifetime owns callback work and close; the timer owns only the next delay. | `go test -race ./examples/authoring/native` |
| W06: Python author | The `tangerg-frame` wheel provides exact JSON, profile-compatible schemas, duplex stdio and approved unary query/command slots for a real Python document plugin. | Go owners generate semantic inputs; the Python session owns local wire work; the launcher joins the original program. | `make test-python` |
| W07: authenticated remote capability | `remote.Driver` binds one exact target to an mTLS endpoint; `remote.Server` accepts the pinned client identity. | The adapter owns authentication, the Frame peer owns the transferred channel and local handlers, and the Host owns grants and binding. | `go test -race ./remote`; `examples/authoring/remote` |

## Observed boundaries

### Planning and offline tools

`ImportFailure` keeps the consumer identity, exact slot declaration and provider
set observed by the rejected resolver operation. A later installation change
does not change that error. `errors.Is` retains the original category: automatic
Service ambiguity, invalid explicit provider sets and required absence remain
different. Collection contributions still accept their legal provider set.

An author can use those facts to supply an explicit choice, repair the required
provider, or correct a malformed selection. That advice belongs in the author
interface; the error does not select another provider or grant authority.

Archive verification executes no plugin setup, import, factory or custom Host
selection. `hostBinding: not_assessed` means no application snapshot and binding
were supplied, even when all archive bytes and declarations are intact.

### Development update

The development application is one concrete document workflow and one browser
profile. The build yields a private module, declaration and client. An unchanged
plugin release and client keep the successfully prepared Realm. Updates compare
against the original record before draining the old client, and retirement
joins the original instance IDs.

Operation observers may leave and later rejoin the same operation. Build failure
preserves the previous callable implementation. A preparation failure remains
observable and is not relabeled as callable. The preview is a read-only document
conversion, so the development loop introduces no command replay policy. Closing
the native Realm first obtains the original client/runtime proof and then joins
the original Node process. A deadline is only a waiting result.

### Python values, calls and lifetime

The distribution imports as `frame_sdk`. Its version comes from the SDK manifest;
portable profile, wire profile, identity limits and wire vocabulary are generated
from the existing Go owners. The installed-wheel tests reuse the shared schema
corpus, including exact numeric spelling, integer/boolean differences, Unicode,
patterns, recursive references and duplicate-value rules.

The document plugin supplies a query and a command and calls back through an
approved host import. A command retains its original business ID. Invalid input
is refused before its handler; an interrupted dispatched call cannot become a
successful result through reconnect or fallback. The reader, pending requests
and actual handlers participate in the original session close. Streaming is
explicitly refused by this unary implementation.

### Authenticated connection and exit

The client captures an exact Host target and verified server name/CA. The server
requires a valid certificate chain and the allowed client's leaf certificate
digest. Capability and scope admission are checked before author preparation,
including after a slow authenticated hello. Both directions use the original
Frame wire and approved session handles on that same bounded connection.

Reconnect establishes a new session. Old exported handles and reverse imports
stay invalid; an earlier dispatched command remains outcome-unknown if its
result was lost. Local socket close and joined local protocol handlers establish
only local release. They do not assert that the independent remote program has
exited. The server's original session Lifetime joins its own handlers, while the
service can continue accepting other authenticated sessions.

## Artifact consumption and evidence

`scripts/go-consumer.py` packages committed HEAD into a temporary module proxy.
It installs the public commands, creates the native author project using the
installed `frame new`, and runs that project's tests in an independent module.

`scripts/check-python-sdk.py` builds and installs a wheel in a separate consumer
environment. The original Go Host talks to a real Python child over pipes; its
exit is joined through the launcher's original `exec.Cmd.Wait`.

`npm run check:pack` consumes a packed SDK. With `-- --artifact <path>` it installs
the supplied archive bytes and validates the same public ESM and type entries.
`scripts/check-published.py --tag <tag>` additionally downloads the GitHub Release
archive and checksums, then consumes the exact Go tag through the public proxy
and checksum service. It requires HEAD at that tag. The release workflow reads
published artifacts; it does not publish anything.

Run generation before the checks and retain its clean diff as projection
evidence. Run `make check`, `make example`, the independent Go consumer and the
existing real-browser workflow on an environment that supplies their documented
runtimes. An unavailable Unix socket, interpreter, browser or package index is a
missing prerequisite, not evidence that the associated scenario passed.
