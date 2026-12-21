# Test standards

Keep a test when its failure identifies a broken product guarantee or a build,
package or release that consumers cannot use. A requirement, a reported failure
or a reproduced defect should explain what the test protects.

## Choose the boundary that owns the result

| Guarantee | Evidence |
| --- | --- |
| An admitted contract accepts and rejects the same values across SDKs | Run the shared corpus through each public SDK. For generated code, compile a consumer and use its exported types or round-trip a value. |
| A caller can install and run Frame | Use the installed CLI, or packed npm entry points from an independent consumer. |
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
- Do not prove Go value semantics. A handle that wraps one owner pointer shares
  it when copied, and reassigning a caller's variable cannot reach a value the
  callee already received. Test the owner's behavior through one handle.
- Do not count how often trusted options, declarations or contract refs are
  read. Test the receiver a callback runs with and the effects a caller sees.
- Multiply dimensions only where they interact. When one owner handles each
  dimension, pick rows that cover every value once, or every pair where pairs
  matter; strict JSON, schema and stdlib rules stay with their owner's tests.
- Control an external input, clock or failed acknowledgement when it exposes
  a real outcome. Subscribe before the action and wait for the resulting event,
  commit or teardown. Use bounded readiness probes for real process startup.
  Repeating a command or extending a timeout can conceal the original failure.
- Retain type, import-direction, build and distribution checks. CI's
  clean-checkout `go generate` step owns drift for every generated artifact.
  Prefer the existing checks to a new lint rule about test style. Give product
  scenarios temporary state, test credentials and local peers.
- Wait out a timeout only when the scenario needs it to expire, and size it to
  that scenario. Run tests that spawn toolchains in parallel, and compile one
  consumer per projected shape, not one per row that shares it.
- Keep tests that reopen a store or runner directory sequential with tests
  that start children. Between fork and exec a child holds a copy of every
  descriptor, so a released lock can still look held to the reopening test.
- A concurrent run lets the race detector see contention. Pin each ordering in
  its own deterministic test instead of repeating the race until it lands.

## Benchmarks

Run before and after a change with the same toolchains, workload and hardware.
Record the revision, platform and concurrency with each comparison. Build the
Node SDK before measuring stdio.

```sh
export GOWORK=off GOMAXPROCS=4
go test -p=1 -run '^$' -bench . -benchmem -benchtime=250ms -count=7 ./runtime/host ./runtime/remote
go test -p=1 -run '^$' -bench 'Benchmark(ArchiveAdmission|SQLiteAuthority|PublicationArtifact)$' -benchmem -benchtime=250ms -count=7 ./runtime/distribution ./runtime/sqlite ./examples/document
go test -run '^$' -bench '^BenchmarkManagedProcessRetirement$' -benchmem -benchtime=1x -count=7 ./runtime/managed
npm run build
go test -tags frame_interop -run '^$' -bench '^BenchmarkNode' -benchmem -benchtime=250ms -count=7 ./runtime/managed
```
