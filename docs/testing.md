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

The [conformance matrix](../conformance/README.md) maps individual guarantees
to commands. The [development guide](../DEVELOPMENT.md) covers prerequisites
and verification against published artifacts.
