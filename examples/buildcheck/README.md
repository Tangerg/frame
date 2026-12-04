# Build and check consumer

This native Go consumer owns
source revisions and the meaning of four independent Points:

- Compiler passes run in an explicit phase order.
- Analyzers run concurrently, then join before a result returns. Required
  failures cancel the batch; optional failures remain diagnostics.
- One formatter is selected by consumer priority. It receives the captured text
  and returns replacement text.
- Around functions receive the captured source and a once-only continuation of
  that check. They decorate its report. The original continuation's failure
  remains part of the result.

Pass the value from `NewSource` to `New`. The resulting Engine uses that
source for its lifetime. `engine.Source()` returns a handle to the same revisions.

All four Points are captured in one Frame Snapshot. Host.With opens one borrowed Access; each typed selection reads source, metadata and value together during its callback. The
engine attaches the original source revision to the formatter's replacement
text. `Source.Apply` admits that exact revision before writeback. The revision
number in CLI output is a display value shared by independent sources.
Frame protects implementation lifetimes; it does not own document revisions or
decide whether a formatter's patch should be applied.

From the Frame module:

```sh
printf '  TODO example  \n' | go run ./examples/cmd/buildcheck -apply
go test -race ./examples/buildcheck
```

The behavioral tests exercise the full Host path, parallel analysis, stale R1
writeback after R2 arrives, required and optional failures, and a continuation
which is called twice or retained after its original invocation.

The [independent analyzer project](../authoring/importpolicy/README.md) adds a
Go import policy using these contracts. It verifies a failed check, a
configuration update and distinct workspace policies against the public module.
