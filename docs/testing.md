# Test standards

Keep a test when its failure identifies a broken product guarantee or a build,
package or release that consumers cannot use. A requirement, a reported failure
or a reproduced defect should explain what the test protects.

## Choose the boundary that owns the result

| Guarantee | Evidence |
| --- | --- |
| An admitted contract accepts and rejects the same values across SDKs | Run the shared corpus through each public SDK. For generated code, compile a consumer and use its exported types or round-trip a value. |
| A caller can install and run Frame | Use the installed CLI, packed npm entry points or installed Python wheel from an independent consumer. |
| Only the original operation can release a resource or settle a retry | Drive the Host and original execution owner. Observe the exit, receipt or reopened SQLite record. A cancelled wait alone proves only that the observer left. |
| Only the current grant authorizes a call | Fence one scope through the public Runtime. Check that an unrelated execution can still use its own grant. |
| A file, process, network or browser boundary enforces a rule | Exercise the real filesystem, child, loopback connection or browser Realm. |

For an in-process library contract, the exported Go or SDK API is the product
entry point. Keep tests of caller-visible values, failure categories and effects.
Use real owners for guarantees that cross a process, persistence or packaging
boundary. A simulated Host that returns a programmed receipt cannot establish
that the work committed. Review appearance and layout visually. Use Chromium
for browser-owned behavior such as module loading, Realm exit and reconnection.

## Review existing coverage

- Keep the clearest proof of each distinct failure. Merge or delete cases that
  recheck the same guarantee through a helper, constructor, generated source
  fragment or simulated UI journey. Before removing a regression's only proof,
  move its assertion to a consumer that would still catch the original fault.
- Control an external input, clock or failed acknowledgement when it exposes
  a real outcome. Subscribe before the action and wait for the resulting event,
  commit or teardown. Use bounded readiness probes for real process startup.
  Repeating a command or extending a timeout can conceal the original failure.
- Retain type, import-direction, generation-drift, build and distribution
  checks. Prefer the existing checks to a new lint rule about test style.
  Give product scenarios temporary state, test credentials and local peers.

## Verification entry points

Run `make check` for the repository gate and `make example` for the live
Go/Node and authoring workflows. For browser-owned behavior, set
`FRAME_CHROME_EXECUTABLE` to the installed Chromium and run
`scripts/check-browser-workflows.sh` from the repository root.

The [development guide](../DEVELOPMENT.md) covers prerequisites and checks
against released artifacts.

## Conformance matrix

| Scenario | Public path | Verification |
| --- | --- | --- |
| Same snapshot, several points, typed metadata and scoped values | Build/check host | `go test ./examples/buildcheck` |
| Optional absence vs mismatch; no activation on invalid grant | Host authoring and admission | `go test ./sdk/go ./examples/authoring/native` |
| Real zero-export process receiving two exact imports | Go host, Node backend, SQLite, real Runner | `npm run build && go run ./examples/document-indexer` |
| External archive profile, offline inspection and fail-closed installation | Distribution and CLI | `go test ./sdk/go/distribution ./cmd/frame` |
| Identical epoch in different authorities; retirement, stale plans and proof replay | Durable browser/SQLite | `go test ./sdk/go/browser ./sdk/go/sqlite` |
| Exit handoff before and after original acknowledgement; streaming and cancellation | Managed process and local Runner | `go test -race ./sdk/go/managed ./internal/runner` |
| Independent ESM/type entry points and resource ownership | One SDK tarball tested with a minimal install and with Node/React dependencies | `npm run check` |
| Installed Python wheel, shared schema corpus and actual Go/Python query, command and reverse imports | Independent Python environment and original subprocess exit owner | `make test-python` |
| Authenticated remote session, stale handles and original handler exit | One real mTLS connection carrying both wire directions | `go test -race ./sdk/go/remote` |
| Browser author development, isolated builds and original Realm retirement | Independent author project using the installed browser SDK, `framedev` and the Go Bridge | `make test-dev` |
| Native project creation, installation and invocation of its word counter | A public Go module artifact and the project created by its installed `frame new` | `python3 scripts/go-consumer.py` |

After building the SDK, run `go test -tags frame_interop -count=1 ./sdk/go/managed`.
The Node relay streams a Go import back through the original Go export call and
forwards a command with its unchanged business identity. A separate
request propagates cancellation across both directions, then probes the still-live session
and checks exactly one durable execution with its original exit handoff settled.

## Benchmarks

Run before and after a change with the same toolchains, workload and hardware.
Record the revision, platform and concurrency with each comparison. Build the
Node SDK before measuring stdio. The Python command measures an installed wheel.

```sh
export GOWORK=off GOMAXPROCS=4
go test -p=1 -run '^$' -bench . -benchmem -benchtime=250ms -count=7 ./sdk/go/host ./sdk/go/remote
go test -p=1 -run '^$' -bench 'Benchmark(ArchiveAdmission|SQLiteAuthority|PublicationArtifact)$' -benchmem -benchtime=250ms -count=7 ./sdk/go/distribution ./sdk/go/sqlite ./examples/document
go test -run '^$' -bench '^BenchmarkManagedProcessRetirement$' -benchmem -benchtime=1x -count=7 ./sdk/go/managed
npm run build
go test -tags frame_interop -run '^$' -bench '^BenchmarkNode' -benchmem -benchtime=250ms -count=7 ./sdk/go/managed
python3 scripts/check-python-sdk.py --benchmark
```
