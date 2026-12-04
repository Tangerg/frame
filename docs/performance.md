# Runtime and storage baseline

The baseline was measured on 2026-11-30 at commit
`734e7328042fe36e0e1baff9ef8e4a353d056c10`. The machine was an Apple M4
with 10 logical CPUs, 24 GiB RAM and macOS 27.2 (26B123), running
Go 1.27.4 on arm64, Node 24.22.2 and Python 3.14.2. The Go runs used
`GOWORK=off` and `GOMAXPROCS=4`, with ordinary local temporary files
and loopback networking. Each row uses seven completed runs. p50 and p95
summarize the means of those runs using the median and nearest rank.
Allocation figures are median Go bytes per operation.

The Python sample used an independent environment with an installed
`tangerg_frame-0.6.0-py3-none-any.whl` built from that candidate.
The wheel's SHA-256 was
`8c97d4835949092262ff5ed713d8700706acfbc6402c5d20e1af3785ea71b90d`.
The Go allocation figures cover only the Go side of a channel.

## Host and execution

| Workload | p50 | p95 | Go B/op |
| --- | ---: | ---: | ---: |
| Direct native value callback | 2.12 ns | 3.65 ns | 0 |
| Single native export through an acquired Use | 695 ns | 1.17 µs | 272 |
| Plan, acquire and close a warm 1-unit graph | 51.6 µs | 82.6 µs | 13,799 |
| Plan, acquire and close a warm 8-unit chain | 688 µs | 1.04 ms | 216,499 |
| Plan, acquire and close a warm 32-unit chain | 4.29 ms | 7.00 ms | 4,215,170 |
| Select and acquire two Points, 4 candidates per Point | 18.4 µs | 22.1 µs | 23,798 |
| Select and acquire two Points, 32 candidates per Point | 86.6 µs | 161 µs | 104,338 |
| Acquire, cancel and join original Use work | 23.3 µs | 30.2 µs | 14,238 |
| Node stdio and approved reverse query, 64 B input | 162 µs | 814 µs | 30,410 |
| Node stdio and approved reverse query, 64 KiB input | 5.79 ms | 10.76 ms | 3,076,150 |
| Installed Python document query, 64 B HTML body | 351 µs | 666 µs | 16,180 |
| Installed Python document query, 16 KiB HTML body | 4.32 ms | 4.55 ms | 422,997 |
| mTLS and approved reverse query, 64 B input | 314 µs | 349 µs | 61,137 |
| mTLS and approved reverse query, 64 KiB input | 2.76 ms | 3.18 ms | 6,395,810 |
| mTLS reverse query, 64 B input, four workers sharing one session | 93.9 µs | 112 µs | 61,084 |

Transport calls reuse already admitted sessions, with one caller except for
the parallel mTLS workload. The parallel result measures elapsed throughput
per completed operation. Python also performs document analysis.

For a Node stream with a 1 ms hold in the first chunk consumer, the first
chunk arrived after 0.874/4.425 ms and the original producer joined
0.406/1.594 ms after cancellation, p50/p95. The workload received exactly
one chunk before each canceled stream joined.

The cold managed Go process workload uses one fresh child per run. Acquire
including snapshot and child start took 265/368 ms. Closing the original Use
took 16.0/40.8 µs. Joining retirement through process exit and durable
settlement took 45.1/68.4 ms. Reading the settled SQLite and runner proof
took 0.583/1.015 ms. Each original runner proof matched the original
SQLite attempt.

## Storage and artifact results

| Workload | p50 | p95 | Go B/op |
| --- | ---: | ---: | ---: |
| Verify and publish an archive, 4 files and 16 KiB expanded | 40.5 ms | 44.4 ms | 248,966 |
| Acquire the published release, 4 files and 16 KiB expanded | 412 µs | 611 µs | 139,914 |
| Verify and publish an archive, 16 files and 1 MiB expanded | 141 ms | 221 ms | 6,984,880 |
| Acquire the published release, 16 files and 1 MiB expanded | 3.58 ms | 14.17 ms | 2,456,600 |
| Commit a SQLite owner update | 53.3 µs | 92.8 µs | 3,202 |
| Open and close an existing SQLite authority | 2.09 ms | 2.18 ms | 69,000 |
| Publish a 2 MiB document artifact | 11.10 ms | 13.28 ms | 34,144 |
| Read and verify the original 2 MiB artifact receipt | 1.52 ms | 2.37 ms | 34,098 |

For equivalent task results, a 64 KiB artifact produced 65,626 inline JSON
bytes or a 196-byte result with a receipt. A 2 MiB artifact produced
2,097,242 inline JSON bytes or a 198-byte result with a receipt. The
original process frame admission rejects the larger inline size.

## Host instance reuse

An allocation profile of the 32-unit workload recorded 19.3% of allocated
bytes in exact JSON parsing and 9.1% in binding digest encoding. The reuse
path was re-encoding each unit's transitive binding even though planning
already checked providers in dependency order.

Commit `e38f482` checks each original unit binding and its held direct
provider instances. Each dependency has already passed the same check
before its consumer can reuse it. Fresh instances still capture their
complete setup binding. The same seven-run workload produced these results.

| Graph size | Baseline p50 / p95 | Reuse p50 / p95 | Baseline / reuse Go B/op |
| --- | ---: | ---: | ---: |
| 1 unit | 51.6 / 82.6 µs | 23.8 / 33.2 µs | 13,799 / 9,568 |
| 8 units | 0.688 / 1.040 ms | 0.098 / 0.136 ms | 216,499 / 45,744 |
| 32 units | 4.29 / 7.00 ms | 1.62 / 2.18 ms | 4,215,170 / 598,486 |

The [exact provider tests](../sdk/go/host/use_realm_test.go) exercise direct and
transitive holds through activation, declaration admission and recovery.

## Reproduce

```sh
export GOWORK=off GOMAXPROCS=4
go test -p=1 -run '^$' -bench . -benchmem -benchtime=250ms -count=7 ./sdk/go/host ./sdk/go/remote
npm ci
npm run build
go test -tags frame_interop -run '^$' -bench '^BenchmarkNode' -benchmem -benchtime=250ms -count=7 ./sdk/go/managed
python3 scripts/check-python-sdk.py --benchmark
go test -p=1 -run '^$' -bench 'Benchmark(ArchiveAdmission|SQLiteAuthority|PublicationArtifact)$' -benchmem -benchtime=250ms -count=7 ./sdk/go/distribution ./sdk/go/sqlite ./examples/document
go test -run '^$' -bench '^BenchmarkManagedProcessRetirement$' -benchmem -benchtime=1x -count=7 ./sdk/go/managed
```
