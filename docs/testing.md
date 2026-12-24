# Tests

Keep a test if its failure means that Frame breaks a promise to its users, or that a
package or a release cannot be used.

## Where to test

| Promise | Test it with |
| --- | --- |
| Both SDKs accept and refuse the same values. | The shared test data, through the public API of each SDK. For generated code, compile a program that uses it. |
| Users can install and run Frame. | The installed commands and the packed npm packages, in a project outside this repository. |
| Only the owner of a resource can prove that it is gone. | The Host and the real owner. Look at the exit, the receipt or the reopened database. A cancelled wait only proves that nobody waits any more. |
| Only an open scope can start a call. | A fenced scope, and another scope that keeps working. |
| The file system, a process, the network or the browser enforces a rule. | The real one. |

- Test a library through its exported API.
- Do not use a simulated Host to show that something was committed.
- Use Chromium only for what the browser decides, such as loading modules, losing a
  page and reconnecting. Judge layout and appearance by eye.
- Break the code once and see a new test fail. In Vitest, for example,
  `toMatchObject({ message: /text/ })` accepts every message. Write
  `expect.stringMatching(/text/)`.

## What not to test

- The same promise a second time, through a helper, a constructor, a piece of
  generated text or a simulated user. Keep the clearest test.
- What Go guarantees, such as that a copied pointer shares its target.
- How often an option or a declaration is read.
- Every combination of inputs. If different code handles the inputs, use every value
  once. If they affect each other, use every pair once.
- What another package already tests, such as the rules of JSON.
- That generated files are up to date. CI generates them again.

Before you delete the only test of a fixed bug, check that another test would find
the bug.

## Time and concurrency

- Subscribe, then act, then wait for the event. Do not repeat a command or raise a
  timeout to make a test pass.
- Let a timeout expire only if the test is about it.
- Give each order of events its own deterministic test. A test that runs
  concurrently is for the race detector.
- Run tests that start compilers and other tools in parallel.
- Do not run a test that reopens a database or a runner directory in parallel with
  one that starts processes. Between fork and exec the child holds a copy of every
  open file, so a lock that was released can still look held.

## Benchmarks

Compare two revisions on the same machine with the same tools and the same load.
Write down the revisions, the platform and the concurrency.

```sh
export GOWORK=off GOMAXPROCS=4
go test -p=1 -run '^$' -bench . -benchmem -benchtime=250ms -count=7 ./runtime/host ./runtime/remote
go test -p=1 -run '^$' -bench 'Benchmark(ArchiveAdmission|SQLiteAuthority|PublicationArtifact)$' -benchmem -benchtime=250ms -count=7 ./runtime/distribution ./runtime/sqlite ./examples/document
go test -run '^$' -bench '^BenchmarkManagedProcessRetirement$' -benchmem -benchtime=1x -count=7 ./runtime/managed
npm run build
go test -tags frame_interop -run '^$' -bench '^BenchmarkNode' -benchmem -benchtime=250ms -count=7 ./runtime/managed
```
