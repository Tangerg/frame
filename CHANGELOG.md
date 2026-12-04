# Changelog

## Unreleased

- Browser hosts open one session with `connectRealm(options)` from
  `@frame/sdk/browser`. It owns the HTTP channels, module evaluations, control
  pump and exit-proof delivery. Resume with `session.reconnect(transport)` and
  await `session.close()`. A Host that rotates credentials can supply `resume`
  for an unacknowledged close. Author clients expose the same operations on
  `client.session`.

- All supported Go imports start at `github.com/Tangerg/frame/sdk/go`.
  Append `browser`, `browser/author`, `contractgen`, `distribution`,
  `mcp`, `remote`, `retirement`, `sqlite` or `wasm` for those integrations.
  Use `frame-migrate <operation> <closed-database-copy>` for offline evidence upgrades.

- Host applications select a `managed.Supervisor` through `OpenLocal`,
  `DialSupervisor` or `NewDaemon`. The runner control protocol is private.
  Use `Supervisor.Observe` for original exit evidence, `frame.ErrUnconfirmedRelease`
  for unknown ownership and `frame.ErrProcessUnavailable` for a refused attachment.

- Import the Go SDK as `github.com/Tangerg/frame/sdk/go` (package `frame`).
  Host embedding, values and call identities use its `host`, `value` and
  `call` subpackages. The repository still publishes one Go module. Regenerate
  clients and restart browser Realms with the matching Go Host and browser SDK.

- Go process plugins import `github.com/Tangerg/frame/sdk/go/process` for
  `Unit` and `ServeStdio`. Hosts use `github.com/Tangerg/frame/sdk/go/managed`
  for supervised execution. The standalone plugin builds without the Runner or SQLite.
  The reflected message schema has a new identity. Drain existing sessions
  and upgrade the Go Host and its Go, Node and Python process peers together.

- **Breaking for Go remote transport users.** Import
  `github.com/Tangerg/frame/sdk/go/remote` to configure the TLS driver or server.

- The Go, TypeScript and Python SDKs live under `sdk/`. Build the
  npm tarball and Python wheel from those directories. The wheel carries the
  generated JSON profiles alongside the `frame_sdk` loader.

- `frame new` generates an SDK-only native word-count service and Host acceptance
  test. It no longer embeds the document workbench. The full native document
  example is in `examples/authoring/native`.

- **Breaking for browser publication cleanup.** Withdraw with
  `{authority, operationId}`; a publication exit names
  `publicationOperationId`. Read the original operation ID from the publication
  handle. Snapshot candidates still use the Host membership ID. An unknown
  publication returns an unknown withdrawal decision. Drain active Realms and
  flush outstanding publication proofs before upgrading both control peers.
  Previously recorded exit evidence remains readable in the existing database.

- **Breaking for browser event routes.** Pass `{id, use}` to
  `session.route(grant, event, listener)`. The `validateRoute` control method
  returns the Host's event contract. Configure `host.Limits.MaxEventRoutes`
  for native and browser routes. Upgrade both control peers together.

- **Breaking for browser import plans and remote adapters.** Send one source per
  slot as `{slot, local}`, `{slot, remote}` or `{slot, absent: contract}`.
  Read the selected contract from `local.contract` or `remote.source.contract`.
  Implement `remote({source, token}, lifetime)` with the generated `RemoteImport`
  from `@frame/sdk/protocol`. The browser entry point drops `AdmittedImport` and
  `RemoteImportBinding`. Rebuild both control peers together.

- **Breaking for browser Hosts and SDK clients.** Read the installed Unit from
  `plan.unit.source` and use `plan.execution.id` as the instance ID in local
  export references. Go callers use `plan.Unit.Source` and `plan.Execution.ID`.
  Read the generation from `plan.execution.generation` and
  public configuration from `unit.configurationJson`. The Host retains the unit
  profile and the private configuration digest. Drain active Realms and their
  pending proofs before upgrading the Host and browser client together.

- **Breaking for managed process Hosts.** Pass the stored Host attempt to
  `supervisor.Observe(ctx, record.Attempt)`. The supervisor checks the
  attempt ID, Host epoch and Runner identity from the original launch.
  Rebuild the Host and `frame-runner` together. Existing Runner journals
  and exit receipts carry all three fields.

- **Breaking for Go execution protection stores.** Implement
  `SettleUse(ctx, approval, proof)` with the original `host.UseApproval`.
  SQLite matches the request and its Host epoch before accepting a local Close.
  Recovery after restart uses the Realm's original execution proof. Existing
  SQLite files keep their stored approvals and proofs.

- **Breaking for Go Point authors and consumers.** All Points capture metadata
  as JSON at publication. Use `value.Number` for exact numbers and implement
  `JSONSchemaModel` for types with custom JSON codecs. An `any` projection
  reads JSON objects, arrays and numbers as `map[string]any`, `[]any` and
  `json.Number`. Read the captured JSON with
  `candidate.MetadataJSON().String()` or `.Bytes()`. A native encoder runs
  during publication, and Go and browser snapshots both see its result.

- **Breaking for browser author projects.** Build a Frame `manifest.json`
  alongside the bundled module. Run `authorhost -state <directory> -package dist`
  or `frame package --source dist --out plugin.zip` against that directory.
  Both use the same release digest. Rebuild old development packages and
  refresh their release pins. A client-only edit can reload independently.
  Stage a standalone project with
  `node examples/authoring/development/project.mjs <author-project> <new-directory>`.

- **Breaking for browser Host applications.** Call
  `bridge.ActivateUnit(ctx, token, root)` to receive the prepared execution in
  the authenticated Realm. Mount the author endpoints with
  `browserauthor.MountRealm(mux, bridge, current)`. The callback returns
  `browserauthor.RealmTarget{Token: token, Release: release}`.

- **Breaking for browser Unit consumers.** Read each captured import as
  `unit.imports[slot].contract` and `unit.imports[slot].optional`.
  Authors still pass a bare service or `optional(service)` to `defineUnit`.
  Rebuild browser plugins and their Host clients together.

- **Breaking for Node process authors.** Pass the Unit definition directly to
  `serve({ id, imports, exports, setup })`. The session captures the original
  setup receiver and normalizes required, optional and collection imports once.

- **Breaking for browser authors.** `POST /activate` returns HTTP 200 and the
  prepared execution, for example `{"id":"view-instance","generation":"1"}`.
  Pass the result of `await client.activate(unit)` to `client.query(execution, query)`.
  The former unit-name lookup could select a module that had only begun loading.

- **Breaking for browser HTTP consumers.** Regenerate with `WriteTypeScriptHTTP`.
  `httpRequest(name, input)` replaces `httpOperations`, `httpRequestPath` and
  `decodeHTTPOutput`. Send its method, path and captured body, check its success
  status and decode the reply with its `decode` method. Browser author projects
  import `connectAuthor` from `@frame/sdk/browser/author`.

- **Breaking for Go hosts.** `Activate`, `ActivateIn` and `ActivateUnit` return
  a prepared `host.BindingPlan`. Pass it directly to `Acquire` or call its
  `Snapshot()` method for storage. A later borrow now checks the original
  candidate reads and execution identities.

- **Breaking for package authors.** The unit's imports and exports now carry
  the published contract references. Replace the manifest's `contracts` field
  with `additionalContracts` only for separately attested references absent
  from every unit. Rebuild and approve archives that used the old field.

- **Breaking for Go hosts and drivers.** Execution attempts are Host vocabulary:
  use `host.Attempt`, `host.NewAttempt`, `host.ExitProof`, `host.AttemptRecord`,
  `host.AttemptState` and `host.MaxExitEvidenceBytes` instead of the `sqlite`
  spellings. New attempts store `source` and `units`. Read their rooted graph
  with `attempt.Binding()`. Read `record.State()` for the derived lifecycle state.
  The record's JSON now carries `acknowledged` alongside the optional `proof`.
  Pass the original proof to `store.AcceptExit(ctx, proof)` and
  `store.ReleaseAttempt(ctx, proof)`. For a Realm Use call
  `store.ReleaseRealmUse(ctx, useID, proof)`. Convert a closed copy of an
  existing SQLite database using the [execution protection migration](sdk/go/sqlite/README.md#migrate-execution-protection).

- **Breaking for author hosts.** The browser author project protocol moved from
  `examples/authoring/browser` to `sdk/go/browser/author`. Retirement diagnostics are
  the public `retirement` package, and `browser.ServeWorkbench` serves a page
  hosting a Bridge with prompt long-poll shutdown.

- **Breaking for example users.** Install or run the example programs under
  `examples/cmd/{authorhost,buildcheck,document,remote-inspector}`. The module
  keeps the importable example applications under `examples/buildcheck` and
  `examples/document`. Examples use the public Frame packages.
  `framedev -realm` defaults to `realm.mjs` in the author project instead of a
  path relative to the working directory.

- Frame depends on the standalone `github.com/Tangerg/scope/jsonschema` module
  instead of the AI core module.

- **Breaking for local stdio peers.** Upgrade Go, Node and Python peers together.
  The hello digest now includes the complete Go message schema, including types
  inside maps and lists. Go profile readers use `profile.Shapes["request"]`.

- **Breaking for SQLite stores.** A Use stays protected while its proof is SQL
  `NULL`. Settlement writes only its original Host or Realm proof. An attempt
  records its original exit proof once and its final acknowledgement separately.
  Convert a backup with [the offline migrations](sdk/go/sqlite/README.md#migrate-execution-protection)
  before opening an existing authority with this version.

- **Breaking for browser control peers.** Send the original Lifetime's
  `closeId` on exit and echo it in the durable acknowledgement. A close can
  settle one scope on its execution. Drain pending proofs with the original
  Runtime before upgrading the Host and SDK together. Recorded receipts keep
  their original evidence in SQLite.

- **Breaking for standard MCP hosts.** Use `mcp.Prompts()`, `mcp.TextResources()`
  or `mcp.Tools(mcp.ToolConfig{MaxCatalogPages: 16})` in either driver.
  Use the same protocol's `Profile()` or `HTTPProfile()` to author the unit.
  Existing archive profile strings keep their meaning.

- **Breaking for browser control peers.** The Go `browser.Protocol` and SDK
  `PROTOCOL` constants are generated from the published control contract.
  Go code generators use `browser.WriteControlProtocol(goOut, typeScriptOut)`.
  Upgrade both peers together and reopen existing browser sessions.

- **Breaking for Go hosts.** `h.ActivatePlan` returns a prepared
  `host.BindingPlan`. Pass it directly to `h.Acquire`, call `RootInstance()`
  for a single prepared root, or use `Snapshot()` for routing data. A browser
  root Use keeps the exact execution that satisfied its original plan.

- **Breaking for Go imports.** Put fixed providers on the matching slot, for
  example `host.ImportDeclaration{Slot: "files", Contract: files.Ref(), Fixed: []host.ExportRef{reader}}`.
  Omit `Fixed` for automatic or caller selection. An empty slice pins absence.
  Archive manifests use `[]host.ImportRequirement`. Durable bindings keep their
  existing JSON identity.

- **Breaking for Go hosts.** Parse a published descriptor with
  `host.ParseDeclaration(ref, data)` and pass the result to `h.Register`
  alongside any typed declarations. Read descriptor bytes from the declaration.
  A rejected browser author contract file leaves the Host available for retry.
  For native contracts, publish the exact `Descriptor()` from the typed
  declaration alongside its `Ref()`. The Host checks the complete native
  identity, including its name, version and kind.

- **Breaking for package authors.** Put Point metadata on the matching
  `units[].exports[]` entry. Go authors use `distribution.Export` with a Host
  export declaration and an optional `value.JSON`. Rebuild packages that used
  the former contribution array before installing them with this version.

- **Breaking for browser control clients.** The Host accepts one
  `{object, metadataJson?}` entry per prepared export in `ReadyReport.objects`.
  A Point supplies its JSON metadata, including `"null"` for a null value.
  To construct a Use grant, take the `object` from each selected entry.
  A plan now has one `unit`. Prepare providers in their own Host executions
  before preparing a consumer. A custom session loader receives
  `(plan, lifetime, modules)` and can call `modules.evaluate(plan, lifetime)`.
  Publish with `session.publish(execution, point, key, metadata, value)` using the
  execution's approved instance. Upgrade the Host and SDK together and
  reopen active browser sessions.

- `framehost.CommitState`, `framehost.InstanceState` and `framehost.AttemptState`
  publish their closed vocabularies through `JSONSchemaEnum`. Value decoding
  refuses an unknown member, and generated TypeScript projects each as a
  string union instead of `string`. The document example's HTTP failure body
  is now `APIFailure` with a closed `FailureCode`.
- **Breaking for Go source.** `distribution.ArchiveDriver.ValidateArchiveUnit`
  receives the unit's `framehost.ReleaseRef` instead of a `framehost.UnitRef`.
  The unit already carries its ID, so a driver that keys targets by unit
  builds `framehost.UnitRef{ReleaseRef: release, UnitID: unit.ID}`. Built-in
  drivers no longer recheck the profile the Host dispatched them by.
- **Breaking for Go source.** `distribution.ErrInvalid`,
  `distribution.ErrCapacity` and `contractgen.ErrInvalid` are removed. Every
  package already reported the same categories through `frame.ErrInvalid` and
  `frame.ErrCapacity`, which callers now match with `errors.Is`.
  `distribution.ErrIntegrity` and `distribution.ErrUntrusted` remain.
- **Breaking for Go source.** `value.DigestOf` is removed. Streaming callers
  write to `value.NewDigester()` and read `Digest()` instead of hashing with
  `crypto/sha256` and converting the sum.
- **Breaking for Go source.** `distribution.ParseManifest`,
  `frame.ProfileDescriptors` and `value.PointerName` are removed; none had a
  caller outside its own package. Releases are read through the Store or
  `distribution.VerifyArchive`, and descriptor shapes through
  `frame.CurrentPortableProfile().Descriptors`.
- On Windows, the content Store and the Runner hold their directory with a
  `.frame-lock` file instead of `.frame-content-lock` and `.frame-runner-lock`.
  Stop every older Store or Runner on a directory before opening it with this
  release: the two versions lock different files. A leftover old lock file is
  ignored.

- Go field projections (`value.Fields` and `value.ShapeOf`) follow the
  declared wire model of a codec or pointer. Callers inspecting private Go
  layouts can use `reflect.Type` directly.

- Source consumers can read the generated Node profiles in `sdk/typescript/src/node`
  and the Python profiles in `sdk/python/src/frame_sdk`.
  `go generate ./scripts` writes both packages. A fresh checkout supports
  `npm run typecheck -w @frame/sdk` immediately after installing dependencies.

- **Breaking for child Use acquisition.** Call `Host.AcquireChild(ctx, parent, plan)`.
  For a unit root, build the plan with `Host.PlanUnit(ctx, parent.Realm(), unit, nil)`.
  The parent supplies the lifetime, scope, Realm and execution ID. A root
  acquisition accepts an application or local instance lifetime. Record
  restoration through `AcquireRecord` takes a root owner.

- **Breaking for native Go authors.** Construct a `host.Unit` and pass it to
  `host.Define`. Return all exports from `Unit.Setup`. A service slot produces
  `slot.Value(implementation)` and a Point slot produces
  `slot.Value(metadata, implementation)`. The same values work for dynamic
  publication. Read imports through the declared `host.Required` or
  `host.Optional` slot with `slot.Get(setup)`. The Host admits the complete
  result before activation.

- **Breaking for `framedev -state`.** Use a new directory under an existing
  parent. Creating that directory claims the session's state. Process mode
  requires a path inside the author project before it creates anything.

- **Breaking for Go source.** Browser author hosts mount activation and seal
  with `browserauthor.MountRealm` and project their contracts with
  `browserauthor.RealmOperations`. The HTTP methods, paths and models are the
  same.
- **Breaking for Go source.** Document file consumers call `FileReader.Read`
  for a retained reference and `FileReader.Reference` to capture a revision.
  A provider constructs the reader with its opened root and byte budget using
  `document.NewFileReader`. The workbench captures revisions through the
  active installation. Existing task bindings retain their native contract
  identity and stored format.
- The Node and Python SDKs package one generated process profile containing the
  vocabulary, message shapes and protocol identity. Go callers can read the
  published byte ceiling with `process.MaxFrameBytes`.
- **Breaking.** Contract generation applies the portable descriptor byte limit
  before invoking a custom decoder.
- **Breaking.** The TypeScript literal emitters are private to Frame's
  generators. `contractgen.TypeScriptStringLiteral`, `PropertyKey`,
  `RuntimePropertyKey` and `QuoteAll` have been removed.
- `select` freezes every child of decoded metadata, including children of an
  object the decoder already froze.
- The Python `Unit` accepts any mapping for `imports` and `exports`, including
  another unit's published view, and keeps its own read-only copy.
- `make check` fails with the affected file names when gofmt reports a file or
  cannot parse one. The root npm lint and format checks run each example
  workspace's own checks.
- **Breaking.** SQLite stores record each owner's admitted write set alongside
  the owner. Reopening checks the installed catalog and the stored grants.
  Earlier stores require a fresh data directory for the new format.
- `distribution.Manifest` finds a unit with `Unit` and an artifact with
  `Artifact`. The browser author example no longer exports `ReadFile`.
- `framedev` reports a failed read of its command input as an error event
  instead of silently ignoring further commands.
- Frame still recovers plugin panics at its callback boundaries, but no longer
  defends against `runtime.Goexit` or against error methods that panic.
  `frame.InvokeCallback` runs the callback on the caller's goroutine, and
  resource close states other than `released` simply leave the resource pending.
- **Breaking.** `value.IsNil` is removed. Frame no longer inspects contexts or
  collaborators for typed nils: a nil context is a caller error, as in the
  standard library, and required collaborators are checked with `== nil`.
- A panicking `JSONSchemaEnum` or `JSONSchemaModel` method now panics through
  type validation instead of becoming a declaration error, as `encoding/json`
  does for a panicking codec.
- The MCP adapter reads each tool result from `CallToolResult.Raw` in the Scope
  SDK fork (v1.9.0-scope.2) instead of observing the SDK's stdio connection and
  replaying and parsing its HTTP traffic.
- The TypeScript SDK classifies failures with plain `instanceof` and error-code
  checks; a proxy or accessor that throws during inspection is no longer
  absorbed. `isErrorCode` is removed from the errors module.
- Python lets `SystemExit` and `KeyboardInterrupt` from handlers and stream
  consumers reach the interpreter. The worker sends a reply only for a
  concluded request.
- **Breaking.** The SQLite store relies on modernc's release semantics. It no
  longer retains connections whose close might be "unconfirmed", tracks cursor
  releases through a driver wrapper, or keeps a statement-policy failure state.
  `Close` performs one shutdown that every caller observes, and a failed `Open`
  or `OpenSchema` returns a zero value. A failed BEGIN or ROLLBACK still
  discards its connection.
- Selection, admission, SQLite transaction and read entry points no longer
  return `ErrInvalid` for a nil callback they invoke immediately, and drivers
  no longer refuse a zero `Setup`. Callbacks stored for later are still checked.
- `managed.New` validates `MaxFrameBytes` against the wire limit for every
  protocol.
- `framedev` names its event kinds and commands; the JSON event stream is
  unchanged.

## v0.8.1 — 2026-12-02

The Node SDK now exports the same `digestJSON`, `compareTokens`, and `exactFields` functions that Frame uses to admit and identify portable contracts. Hosts can reuse them when they add their own descriptor fields.

## v0.8.0 — 2026-12-02

- Browser acquisitions share the original Realm's control queue. The SDK can deliver release proofs during a long poll and acknowledges an explicit task close before returning.
- A trusted document host can settle the original Realm after witnessing its destruction. The bridge exposes outstanding executions and Uses, and process retirement can consume late evidence from the original runner.
- Store imports can inspect verified capture contents before publication. Contract generation publishes method projections alongside the host's descriptor and identity. The TypeScript SDK exports the portable name and digest validators.

The [v0.8.0 upgrade guide](docs/releases/v0.8.0.md) covers the import signatures, document ownership and TypeScript entry points.

## v0.7.0 — 2026-12-01

- Hosts can run bounded WebAssembly transforms and WASI Preview 1 commands.
  Preparation links and instantiates the guest before the service becomes callable.
- The Python SDK supports streaming in both directions over managed POSIX stdio.
  `framedev` reloads standalone Node and Python plugins and independent browser
  author projects. Browser authors can run their readiness query in Chromium.
- The distribution store supports Windows NTFS. The managed Go stdio Runner
  supports Windows named pipes. Applications can opt into Linux cgroup v2 or
  Windows Job Objects to join an entire execution tree on shutdown.
- The MCP adapter supports approved tools, text resources and prompts over
  managed stdio and Streamable HTTPS. Remote Frame units can each use their
  own mTLS endpoint and credentials.
- `frame contract diff` compares portable descriptors. `frame verify` can check
  archive signatures against an application's pinned Ed25519 publisher key.
- **Breaking.** Host updates return the affected instance IDs. Archive drivers
  receive the exact unit reference during validation. Remote configuration and
  MCP tool declarations change how callers specify their targets.
- The Buildcheck example binds each patch to the source revision it checked.
  The document workbench can rejoin a converter update and download the artifact
  recorded by the original publication.

See the [v0.7.0 upgrade guide](docs/releases/v0.7.0.md) for the changed Go APIs,
author project layout and installation commands.

## v0.6.0 — 2026-11-30

Upgrade guidance is in [the v0.6.0 release notes](docs/releases/v0.6.0.md).

- `framedev` builds the document browser author example in private directories,
  commits through `Host.Update` with the original expected record, joins the
  retired Realm and verifies the replacement with an actual read-only conversion.
  Build failure and stale installation records stop the update before it
  requests retirement. Observers can rejoin the same update. A second preview
  is refused while the first is pending, and shutdown can join an in-flight
  conversion. The current Realm supplies the bytes, URL and digest for its
  captured module.
- The `tangerg-frame` Python wheel provides exact JSON, the generated portable
  schema profile, approved duplex stdio query/command calls, original command
  IDs and joined handler lifetimes. Its document analysis author example runs
  from an installed wheel against a real Go Host. Streaming is explicitly
  refused by this initial Python implementation. A plugin can start retirement
  from an owned handler. A later protocol close joins that original cleanup.
- `remote` connects one exact Host target to an authenticated mTLS endpoint.
  Calls and reverse imports share the existing process protocol; reconnects
  create fresh sessions and never replay commands or rebind stale handles.
  `process.Connect` takes ownership of the authenticated channel for the
  original Setup and rechecks admission after a slow hello.
- `frame new` embeds the native author's original sources and acceptance test.
  The independent module consumer installs the command and tests the generated
  project against its coordinated Frame version.
- Published-release CI verifies the downloaded SDK tarball and Python wheel
  against `SHA256SUMS`, installs both in independent environments, and consumes
  the coordinated Go tag through the public module proxy and checksum service.
- `host.ImportFailure` exposes the original consumer, import and provider set
  when declaration planning rejects an ambiguous choice, invalid provider set
  or required absence. Go callers retain the original error category; JSON and
  human output use the same captured facts without rerunning selection.
- **Breaking:** `BindingChoice` applies to open slots reached by the selected
  roots. Planning rejects a choice for a fixed slot or an unreachable unit.
  Exact choices remain valid when unrelated automatic candidates change.
- `frame inspect` and `frame verify` report `hostBinding: not_assessed` and
  accept `--format text`. Archive integrity does not imply Host profile support,
  exact binding or execution authority. JSON remains the default output.
- **Breaking:** `distribution.VerifyArchive` takes an optional expected digest
  pointer and returns `VerifiedArchive`. Its archive digest and release come
  from the same bounded capture.
- `process.Serve` closes its channel if author admission fails and reports
  channel-close errors with the original conversation result.
- The independent Go module consumer runs the native author's real
  conversion, resource release and partial-setup recovery exercises, and reads
  import diagnostics through the exported Host package.
- The native author exercise demonstrates fixed-delay polling owned by the
  original Lifetime, including a stop waiter leaving before an active callback
  exits. It uses the existing work API without adding a scheduler.

## v0.5.0 — 2026-11-23

Upgrade guidance is in [the v0.5.0 release notes](docs/releases/v0.5.0.md).

- **Breaking:** The local stdio protocol projects its `hello` reply shape into
  `process.WireShapes.Description` and therefore into the protocol digest. The
  Node SDK admits its own description against that shape, so Go and Node can no
  longer drift on its members. Rebuild the SDK; peers built from v0.4.0 refuse
  the new protocol at hello.
- **Breaking:** `process.Protocol.Prepare` names its frame limit
  `maxFrameBytes`. The default local protocol alone checks that limit against
  the published wire maximum; `process.New` no longer infers it from a profile
  name, so a custom protocol reporting `local-process` owns its own limit.
- **Breaking:** `host.Host.SetEnabled(ctx, id, bool)` becomes `Enable(ctx, id)`
  and `Disable(ctx, id)`.
- **Breaking:** `host.Candidate` embeds `host.CandidateRef`; candidates expose
  `InstanceID` and `MetadataJSON` directly. Point candidate reads no longer run a
  separate readability check ahead of the metadata decoder that owns it.
- **Breaking:** `sqlite.Attempt` drops `Parent`, which no driver produced. Scope,
  scope generation and instance generation are recorded together or not at all;
  SQLite no longer encodes a browser-specific rule, and the browser driver keeps
  matching the exact recorded scope.
- **Breaking:** `browser.BridgeConfig.MaxRoutes` bounds event routes granted to
  Realms. They previously borrowed the unrelated pending-execution limit.
- **Breaking:** Remove the Qimu managed MCP profile: `mcp.ManagedProtocol`,
  `ManagedProfile`, `ManagedExport`, `ManagedContract`, `ParseManagedContract`,
  `ManagedCallback`, `CallbackReceiver`, `WithInvocation` and `MANAGED.md`.
  Qimu is Flame's former framework and no consumer used the profile.
  `process/mcp` keeps the standard `Tools` profile and `Transport`; an
  application that needs its own MCP methods implements `process.Protocol` over
  `mcp.Transport`. Pure calling evidence stays in `frame/call`.
- **Breaking:** `host.Dependency` becomes `host.ReleaseRef`, and
  `CompactDependencies` becomes `CompactReleases`. `UnitRef` embeds `ReleaseRef`
  and `ExportRef` embeds `UnitRef`, so each reference spells the installation
  and release once. Replace `ExportRef.Unit()` with the `UnitRef` field and
  `UnitRef.Dependency()` with the `ReleaseRef` field. Composite literals that
  name the promoted fields still compile, and the JSON shapes are unchanged.
  `UnitRef` and `ExportRef` print as `installation/unit[/export]`.
- **Breaking:** `host.UnitDeclaration.RequirePortable` owns the rule that an
  out-of-process unit binds only portable contracts; the process driver and
  `distribution.Unit.ValidateProcessEntry` both apply it. `distribution.Unit`
  exposes `Declaration()` and delegates identity, slot and export validity to
  the Host declaration instead of re-implementing it.
- **Breaking:** `browser.RealmID(realm)` becomes `Realm.HostRealm()`.
- **Breaking:** `contractgen.Generate(GenerateConfig)` replaces positional
  source and directory strings. `contractgen.StandardInput` names standard input,
  and every requested Go projection must name its path.
- **Breaking:** `sqlite.Database` owns its transactions:
  `Connection(ctx, db)` becomes `db.Executor(ctx)`, and `RunInTx`,
  `RunReadSnapshot`, `RunIndependentTx` and `InstallSchema` become methods of
  the same name.
- **Breaking:** `distribution.Store.ImportDirectory` and `ImportArchive` return
  the `Lease` that holds the published release. The `...Held` variants and the
  snapshot-only variants are removed; call `Lease.Snapshot` and `Lease.Close`.
- **Breaking:** `mcp.Tools.Result` returns a closed `mcp.ToolResult`
  (`StructuredResult` or `EnvelopeResult`) instead of the boolean `FullResult`
  predicate; an unknown value is refused at preparation.
- **Breaking:** The portable profile drops `maxTokenBytes`. The SDK enforces
  Frame's one name rule through a single `validName` predicate over the
  generated `MAX_NAME_BYTES`, and one `validDigest` predicate, for both its
  browser and Node entries.
- `value.PointerToken`, `PointerName`, `PointerNames` and `DefinitionPointer`
  own JSON Pointer spelling for both schema admission and contract generation.
- Free functions over one type become its methods across the runner, Host,
  browser, distribution, SQLite and contract generator. The browser bridge
  returns typed ready problems, the Host's lifetime authority field is named
  for what it is, and no-op handle copies are removed.
- **Breaking:** `sqlite.NewAttempt(setup, realm)` is the one projection of a
  preparation onto its durable attempt; the process and browser drivers no
  longer assemble it separately. Every attempt records its scope, scope
  generation and instance generation, so the optional scope triple is gone.
  Stored attempts without those members no longer decode.
- **Breaking:** `distribution.Limits` fields gain the `Max` prefix every other
  limit uses: `MaxEntries`, `MaxExpandedBytes`, `MaxArchiveBytes`,
  `MaxManifestBytes` and `MaxCompressionRatio`.
- **Breaking:** Schema profile constants are named after their type:
  `SchemaChildrenMap`, `SchemaChildrenSchema`, `SchemaChildrenArray`,
  `SchemaEdgeSame`, `SchemaEdgeDescend`, `SchemaValueString` through
  `SchemaValueArray` (formerly `SchemaValues`), and `SchemaTypeNull` through
  `SchemaTypeString`. Their wire spellings are unchanged.
- **Breaking:** `browser.HTTPEnvelope.Input` is a `jsontext.Value`.
- **Breaking:** A release is one `manifest.json` and its artifacts. Remove
  `distribution.Lock`, `LockName` (`plugin.lock.json`), `ParseLock`,
  `Lock.Verify`, `Manifest.Lock` and `Manifest.Release`: each restated facts the
  manifest already owns. `Manifest.Identity` is the release digest and
  `Manifest.Canonical` returns a `value.JSON`. `Build` returns the archived
  `Release`; `Release` drops `Lock`; `Trust` receives
  `(ctx, Source, Release)`; `LockedRelease` becomes `Dependency`. `frame package`
  reports `archiveDigest`, `releaseDigest` and `manifest`, the vocabulary of
  `frame inspect`. Rebuild archives; one holding `plugin.lock.json` lists an
  undeclared file and is refused.
- **Breaking:** `host.UseOwner.Held` and `sqlite.OwnerSchema.References` return
  the release digests the queried installation still needs. The Host builds
  each `ReleaseRef` and its canonical order, so an owner can no longer answer
  for another installation.
- **Breaking:** `host.BindingSnapshot.CanonicalJSON` becomes `Canonical`, a
  `value.JSON` whose `Digest` is `Identity`; equal bindings compare equal. The
  identity spelling sorts object members, so retained binding identities change.
- **Breaking:** `process.Driver` owns admitted creation: creations queue in the
  Driver, where cancellation still yields the runner's non-dispatch proof, and a
  dispatched `Runner.Launch` is joined rather than cancelled. Cancellation can
  no longer discard a launch acknowledgement and leave an unknown creation.
  Applications drop their own launch-serializing `Runner` wrappers.
- **Breaking:** `host.WithPlan(ctx, host, plan, grant, call)` becomes the method
  `Host.WithUse(ctx, grant, plan, call)`, the `Use` counterpart of `Host.With`.
- **Breaking:** `Host.Restore` confirms its projection through the new
  `host.InstallationStore.ConfirmRestoredInstallations`. Callers no longer call
  `sqlite.Store.ConfirmRestoredInstallations` after restoring; custom
  installation stores implement it.
- `mcp.Tools` names the first missing tool in sorted order, so an incomplete
  catalog reports the same error on every run.
- `host.NewDescriptorContract[T](name, version, descriptor)` binds a published
  portable descriptor and derives its digest, kind and mode; `BindContract`
  stays the verifier of a received `ContractRef`.
- `value.JSON.Decode` decodes an admitted document under Frame's codec policy,
  replacing hand-written `RejectUnknownMembers` and `Numbers` options.
- `@frame/sdk/json` exports `projectNumbers` and `ProjectedJSONValue` to project
  every number of a document exactly or refuse it.
- `frame.ProtocolNamespace` composes the capability, Point, browser control and
  MCP command metadata identifiers instead of four independent spellings.
- The browser control handler reports an interrupted request body as a bad
  request; only an exceeded byte limit reports `413`.
- `host.DeliverEvent` reports missing arguments as `frame.ErrInvalid`;
  `frame.ErrContractMismatch` now means only a route of another event contract.
- Generated Go projections derive the value package import path from that
  package. SQLite opens every pool, including schema rehearsal, through one
  connector, and time formats address their pattern's named groups.
- `value.Null` is the single spelling of the JSON null document. The SQLite
  `execution_id` column follows the `UseApproval.ExecutionID` field tag instead
  of repeating its member name. Process problem codes are admitted from the
  decoded wire specification rather than a second hand-written list.
- `runner.DirectoryFlag` and `runner.SocketFlag` name the runner executable's
  flags for both `runner.Daemon` and `cmd/frame-runner`.
- Go codec admission errors use the `value:` owner prefix; portable profile
  errors keep the `portable:` vocabulary shared with the Node SDK. Browser
  TypeScript emission errors use `browser:` and contract generation errors use
  `contractgen:`.
- Remove the historical audit and remediation reports from `docs/`; git history
  and release tags retain them.

## v0.4.0 — 2026-11-17

Upgrade guidance is in [the v0.4.0 release notes](docs/releases/v0.4.0.md).

- Remove the qualification workflow pinned to Flame's former Qimu integration.
  Current Flame owns a different business protocol and an application adapter over
  `process.Protocol`; it is not a peer of the optional Qimu profile. Application
  protocol qualification stays with that owner. Frame's independent module,
  packed SDK, generic Go/Node and MCP profile checks remain the framework gates.

- **Breaking:** Calling-owner evidence moves from `process/mcp` to the pure
  `call` package. Replace `mcp.Invocation`, `mcp.Origin`, `mcp.Target` and
  `mcp.ErrInvocationConflict` with `call.Invocation`, `call.Origin`, `call.Target`
  and `call.ErrConflict`. Replace `mcp.Refusal` and `mcp.InvocationConflictCode`
  with `call.Refusal` and `call.ConflictCode`. `mcp.WithInvocation` accepts the
  same evidence from its new owner. JSON shapes and validation are unchanged;
  generated schema definition names can change with Go package identity, so
  rebuild contracts and their consumers together. MCP refusal decoding and
  outcome proof, callback grants and transport remain in `process/mcp`.
  Pure protocol, domain and delivery consumers no longer need that optional adapter.

## v0.3.0 — 2026-11-16

Upgrade guidance and release qualification are in [the v0.3.0 release notes](docs/releases/v0.3.0.md).

- Require Go 1.27.4 or newer, including CI and external consumers. This removes
  the Go 1.27.3 standard-library exposure to GO-2026-6859. `make check` includes
  the pinned `govulncheck` gate; `make tools` installs the verification tools.

- Protection transactions now derive recovery from original commit, rollback,
  connection-release and stored-integrity evidence. A confirmed rollback after
  cancellation or statement failure leaves admission writable, so the business
  owner can persist its terminal receipt. Unknown commits, unconfirmed disposal
  and corrupt protection records still fence admission. Remove the outer
  error-based `fenceUnlessRefused` policy.
- Runner attachment reports `runner.ErrUnavailable` for an exited or uncreated
  original child and for an attachment being retired; only runner shutdown
  reports `frame.ErrClosed`. Unknown exit remains `runner.ErrUnknown`, and exact
  runner identity and epoch checks precede process-state classification. The
  runner control protocol carries the new `unavailable` error category.

- **Breaking:** `Host.Restore(ctx, plugins)` reads the Host's original durable
  authority inside the same maintenance admission as projection. Remove the
  caller-supplied installation records: an earlier read can no longer overwrite
  a later commit or execute superseded configuration. Volatile Hosts have no
  installation restoration authority. Restoration joins the Host's original Work
  lifecycle, so close waits for the actual read and refuses late projection.

- **Breaking:** Instances now own their actual start claims, each composed with
  an original instance hold. Remove the independent start counter. Authoritative
  retirement ends outstanding claims before draining consumers; every such
  `RunningUnit.Stop` joins that original retirement, including late proof, and
  terminal handles no longer retain Host or plugin objects without a manual Stop.
  Start claims share the instance's existing Work capacity and can return
  `ErrCapacity`. Preparation reserves its own original Work before claims can
  consume capacity; its one conclusion releases the interval on publication,
  failure or abandoned planning. `sdk/go/host/preparation.go` owns that complete flow.

- **Breaking:** A captured portable member can still be borrowed across Realms,
  but `BindingPlan.Snapshot` now refuses recovery evidence if its original held
  provider graph belongs to another Realm. Declaration routing alone cannot
  reconstruct that execution. Recreate any such previously retained business
  bindings from a capture in their original Realm. Captured plans now own one
  exact instance-root set for validation and borrowing; acquisition no longer
  rebuilds that set from publications and unit roots or rehashes declarations as
  a substitute for original instance identity.

- **Breaking:** `CloseCauses.Join` accepts separate variadic errors and preserves
  original failure identities when composing close results. Match
  `CloseOutcome.Err()` categories with `errors.Is`; its concrete conclusion no
  longer masquerades as another original failure. `ResourceState` projects only
  Frame's own conclusion and preserves opaque errors without unwrapping them.
  Remove recursive error-tree stripping. Use retirement now owns its original
  cause observation through physical exit, durable settlement and reference
  release, then drops it for terminal handles. Settlement retries and `WithPlan`
  retain early cleanup errors without duplicating them in parent observations.

- Host instance withdrawal now dispatches its original retirement worker in the
  same commit as membership and export removal. Current membership alone owns
  that transition; remove the separate `retireOnce` flag, caller retirement lists
  and deferred startup repair. Binding refusal, preparation failure, final start
  relinquishment, explicit retirement and installation changes share that path.
  A slow or interrupted installation confirmation cannot strand withdrawn Ready
  or preparing instances. Accepted Uses still drain and unconfirmed execution
  still requires its original exit proof before a successor can prepare.

- **Breaking:** Host refuses reuse of a consumer whose original provider holds
  differ from the physical graph being prepared, even when the logical binding
  identity is equal. This prevents preparation in another Realm from starting
  replacement providers while handing off the original shared consumer. The
  refusal happens before new Setup, preserves accepted borrows and permits a
  fresh realization after the shared consumers retire. Binding preparation owns
  exact-instance capture; declaration plans validate themselves without a Host
  forwarding method.

- Host start claims now span binding admission, instance preparation and handoff.
  A canceled or failed start relinquishes its original claim; the final claim
  retires that same instance instead of leaving an unclaimed Ready startup.
  Concurrent waiters retain independent claims, and unconfirmed exit still blocks
  a successor until the original Lifetime proves release. Binding preparation owns
  its original instance set and planning cleanup; remove the `startBinding`
  decorator and the second lookup that created a claim only after readiness.
- Reject known Use ownership cycles before dispatching instance preparation.
  Recheck that same ownership policy at handoff, so borrows created during Setup
  cannot introduce a cycle after the original check. A refused graph concludes
  only its newly admitted instances and leaves accepted borrows intact.

- **Breaking:** `sqlite.Store.RecordAttempt` returns `(host.CommitState, error)`.
  Process and browser preparations reserve their original exit owners before
  writing protection. Failed resource admission no longer writes a compensating
  attempt; definite refusal retires locally. Unknown acknowledgements keep the
  same cleanup record and settle through `SettleAttempt` with the exact original
  request and non-dispatch proof. Browser retirement joins that original write,
  including interruption, and Poll exposes only confirmed approvals. Remove the
  browser registration wrapper and its error-derived uncertainty flag.

- **Breaking:** `host.ExecutionProtection.ApproveUse` and `sqlite.Store.ApproveUse`
  return `(host.CommitState, error)`. The original transaction owns that conclusion.
  Definite refusal skips durable Use settlement and leaves healthy admission open;
  committed or unknown approvals retain their original release obligation even
  when acquisition fails. SQLite consumers use transaction conclusions directly
  while submission journals retain authority over their logical settlements.

- **Breaking:** remove `host.Use.BeginClose`. Use `Use.Close` to join physical
  exit and durable settlement, or `Use.Lifetime().BeginClose` for physical exit
  evidence alone. Work completion follows original interval membership; instance
  retirement joins its Lifetime's close without caching another operation.
  Remove the `instanceRetirement` state carrier; the instance owns that lifecycle.
- Host shutdown uses the original child resource graph for instance retirement
  and Watch termination, preserving the original cancellation cause even when
  a close observer cancels before child cancellation runs.

- **Breaking:** `host.Candidate` carries its decoded `Metadata` field;
  `Candidates` decodes each member once and reports a codec failure, and the
  `Metadata()` method is removed. Selection rules compare data directly. The
  document example owns `PreferredConverter`, `OrderValidators` and
  `ValidationOrderRule`, which the native authoring example reuses.
- **Breaking:** `frame.ResolveLimit` is generic over `frame.Bound`, and every
  configured limit in distribution, SQLite, browser and the runner resolves
  through it. A negative limit reports `frame.ErrInvalid` everywhere.
- **Breaking:** `host.ParseBinding`, `distribution.ParseManifest`,
  `ParseLock`, runner receipts, the stdio wire document and CLI inputs decode
  through `value.DecodeValue`, so a missing required member is refused like an
  unknown one.
- **Breaking:** `browser.Fence` is renamed `browser.ScopeRef` and is embedded
  in `LocalPlan`, `UseGrant`, `CloseProof` and `RevalidatedExecution`; the
  wire members are unchanged.
- **Breaking:** rename `host.CommitSucceeded` and `host.CommitRejected` to
  `host.Committed` and `host.NotCommitted`, matching their spellings.
  `host.InstallationChange` has explicit `before` and `after` members.
- Browser control receipts and SQLite owner schema identities use explicit
  JSON members instead of Go field names.

- **Breaking:** the remaining handles report their unissued zero value with
  `Valid`: `frame.Close`, `host.ScopeGrant` (replacing the private `issued`),
  `host.Snapshot`, `host.BindingPlan`, `sqlite.Store`, `distribution.Store` and
  `distribution.ResourceDriver`. `process.New` refuses a zero Store instead of
  inferring one from a zero epoch.
- **Breaking:** `host.Change` carries only a contract revision. A closed Watch
  reports why it ended with `Watch.Err`; changes already delivered stay readable.
- **Breaking:** remove `host.Admission.Held`; `Retained` is the one read of
  business-owner dependencies. Add `host.UnitRef.Export`.
- **Breaking:** `frame.CloseOutcome.Pending` names only resources; the new
  `ActiveWork` counts unfinished work intervals.
- **Breaking:** release manifests and locks drop `schemaVersion`; strict
  decoding refuses any other shape. Manifest identity, locks and the archive
  documents use the value encoder, and `Lock.Verify` compares fields instead of
  encodings.
- **Breaking:** the stdio hello exchanges a derived `protocol` digest of
  `wire.json` and every message shape instead of a hand-maintained `version`.
  `process.CurrentWireProfile` replaces `process.Shapes`, and the SDK reads
  `wire-profile.generated.json`.
- **Breaking:** `runner.Observation`, `ExitReceipt` and `AbsenceProof` embed
  `runner.AttemptRef`; `Observation.Reference` is removed. Invalid runner limits
  report `frame.ErrInvalid`. The journal and identities use one JSON encoder.
- **Breaking:** `host.UseApproval` has explicit JSON members, and SQLite indexes
  the execution identity through them. Stored submission states use SQLite's
  own snake_case spellings. `sqlite.UseRecord.Released` is a method derived
  from its proof.
- Optional scalar members use `omitzero`, so JSON v2 omits a zero PID,
  generation or annotation flag as intended. Native contract identities use the
  canonical value encoder.

- **Breaking:** a Host has one `host.Config.Authority`. An `Admission` is a
  volatile authority; a `host.Durable` such as `sqlite.Store` also owns the
  creation epoch, installation persistence and execution protection, and the
  Host derives the gate and epoch from it. `Config.Admission`, `Config.Epoch`,
  `Config.Installations`, `Config.ExecutionProtection`, `sqlite.Store.IsAuthority`,
  `host.DurableAuthority` and `UsesAuthority` are removed; adapters compare
  `Host.Durable()` or `Setup.Durable()` with their configured Store.
- **Breaking:** `host.ImportDeclaration` names only a slot, contract and
  optionality. A unit fixes exact providers with `UnitDeclaration.Fixed`
  (`SlotProviders`); bindings hold resolved `host.ImportBinding` values. A nil
  provider list no longer means "unresolved", and `distribution.Import` and the
  authoring fixture's `AuthorImport` are replaced by `host.ImportDeclaration`.
- **Breaking:** `BindingSnapshot` drops `FormatVersion` and replaces the
  string `Rule` with the typed `Selection` digest. Snapshot identity uses one
  JSON encoder, so nil and empty arrays share a spelling.
- **Breaking:** `InstallationRecord` no longer repeats the release's unit
  declarations; the restored `Plugin` owns them. `Host.DeclaredExports` lists
  the exports enabled installations declare for a contract.
- **Breaking:** move `frame.Target` to `mcp.Target`, its only consumer.
  `frame.ResolveLimit` returns the resolved bound instead of writing through a
  pointer. Root errors use the `frame:` prefix and Host errors `host:`.
- **Breaking:** runner exit proofs use one `runner-exit` kind; the receipt's
  state distinguishes exit from refusal. The runner journal drops its
  hand-maintained `version` member.
- Add `frame.Method.Streaming`. `frame.ContextError` returns the bare category
  when a context carries no distinct cause.
- `distribution.Open` defaults each zero limit independently; narrowing one
  limit no longer refuses the store.
- **Breaking:** every issued capability is a value handle with one unissued
  zero state reported by `Valid`: `frame.Work` and `ResourceHandle`;
  `host.Use`, `Setup`, `Access`, `Watch`, `RunningUnit`, `EventRoute` and
  `PublicationRequest`; `sqlite.Database`; `distribution.Lease` and
  `ResourceDriver`. Pointer-to-handle signatures (`*host.Setup`, `*frame.Work`,
  `*host.Use` and the rest) take and return values; `UseConfig.Parent` is a
  `Use` whose zero value means no parent.
- **Breaking:** exit proofs no longer consume `sqlite.Config.MaxRequestBytes`.
  Proof fields are bounded names and evidence is bounded by
  `sqlite.MaxExitEvidenceBytes`, so any valid proof is storable. The probing
  methods `CheckExitCapacity`, `CheckExitEvidenceCapacity` and
  `CheckRealmUseExitCapacity` are removed.
- Binding plans are a closed pair of declared and captured variants; a
  publication's metadata is either its admitted wire document or a detached
  native snapshot. Neither carries fields meaningful only to the other.
- Typed decoders use strict JSON v2 (case-sensitive members, no duplicates or
  trailing data), and the SQLite store encodes persisted rows with the same
  codec it decodes them with.
- SDK: `ConnectionState` names the browser Runtime's connection lifecycle,
  `Release` is one shape over `ReleaseState`, and the Node SDK refuses a profile
  keyword topology it cannot interpret instead of ignoring it.
- **Breaking:** move plugin Host, declaration, binding, selection, admission and
  authoring APIs to `github.com/Tangerg/frame/host`. Construct a Host with
  `host.New(ctx, host.Config{})`; Host budgets use `host.Limits`. The root
  package owns callable contract semantics and resource lifetimes. No aliases
  or forwarding facade remain at the module root.
- **Breaking:** Lifetime, Host and Admission are value handles over private
  owners. Copying a handle shares the original resources, catalog, generation
  sequence and scope/recovery authority; replacing a caller's variable cannot
  replace any of those facts. Invalid constructors return unissued handles.
- Give each Host an issuing lifecycle domain and inspect resource dependency
  identities without exposing owning Lifetimes or retaining a parallel ledger.
- Replace release-settlement report counters and channel-derived policy with
  explicit states and observed failure identities. An overlapping close cannot
  authorize a retry of a failure it did not observe.
- **Breaking:** remove the `portable` package. Root `frame` owns capabilities,
  methods, invocations and typed calls; `value` owns schema and codec admission.
  Move `portable/contractgen` to `contractgen`. Move process-neutral service
  interfaces, implementations and `ErrOutcomeUnknown` to `frame`; replace
  `process.NewMember` and `process.Member` with `frame.NewTypedMethod` and
  `frame.TypedMethod`. No compatibility aliases are retained.
- Share one identifier grammar through `frame.ValidName`. The generated portable
  profile derives its token bound from `frame.MaxNameBytes`; callable limits
  belong to Frame and data validation budgets belong to `value`.
- Refuse a zero, unadmitted capability before assembling a typed service.
- Admit known Frame capability semantics at contract construction and descriptor
  registration. Reject mismatched references and invalid methods before setup.
  Retain the admitted model in the contract registry and expose it through
  `Host.Capability` and `Setup.Capability`, replacing adapter-side descriptor
  lookup and reparsing. Point and service lookups use the same value-contract owner.
- Share cancellation reporting through `frame.ContextError` and typed-nil
  classification through `value.IsNil`, including native author sources and
  codec model admission.
- **Breaking:** move example commands to `cmd/authorhost`,
  `cmd/buildcheck` and `cmd/document`. The document command
  replaces the separate Web generator with `-command generate -out <path>`.
- Reject invalid document commands before opening state. `run` and `status`
  require the original task identity. Each invocation owns its flags and shares
  one cancellation context across task execution and server shutdown.
- Publish repository protocol projections through atomic file replacement,
  preserving previous hard links and refusing symbolic-link targets.

## v0.2.0 — 2026-11-10

- Protect native resource work through `Use.Enter` and retain dynamic publication
  callbacks in the original instance lifetime. Reserve cleanup before acquisition.
- Conclude private installation receipts on every unsuccessful exit and require
  recovery when retained submission evidence is missing or incomplete.
- Sync final release permissions and nested directory entries before issuing
  artifact leases. Validate operation-specific runner requests before dispatch.
- Observe asynchronous SDK callback failures without manufacturing release proof,
  capture browser selection data once, and repair generated type and enum edges.
- Require `github.com/Tangerg/go-sdk` v1.9.0-scope.1. MCP sessions bound retained
  incoming calls and notifications until their handlers and response writes
  finish, and close on overload. Negotiated protocol versions reach the original
  transport through the tool-result connection. Caller cancellation retains its
  error category when connection shutdown races with it.
- Reject dynamic Use ownership cycles using the original resource and provider
  edges. Caller-owned EventRoute handles no longer hold the Host's mutable
  release identity; copies share the same opaque authorization.
- **Breaking:** a Host-created Setup or Use lifetime cannot own another Host's
  Use or serve as another Host's lifetime. Its dependency graph belongs to its
  original admission authority. Application-created lifetimes can still own
  work across multiple Hosts.
- Keep portable metadata as one admitted immutable wire value. Typed reads
  decode detached projections through the original codec model. **Breaking:**
  `Candidate.Metadata` now returns `(M, error)`; callers must handle decoding
  failure before ordering or using metadata. Native metadata encoders receive
  detached values and cannot mutate published state.
- Resolve typed value admission, nullability and generated schemas from the
  same codec model. Refuse incomplete codecs, private-only unencodable structs,
  lossy nullable `omitzero` declarations and a second `jsonschema:"nullable"`
  declaration. Keep explicit `omitempty` semantics.
- Close browser publication interruptions, transient reconnect failures,
  oversized route admission and uncertain Snapshot receipt reservations through
  their original owners. A lost reservation acknowledgement no longer prevents
  closing that Snapshot identity.
- Capture SDK option values and callbacks once, retain their original method
  receivers, and capture React object identities at binding. Node error
  diagnostics cannot replace a stream's first failure or prevent Peer closure.
- Bound directory enumeration before allocation and keep MCP discovery inside
  the original page budget. Preserve cancellation categories and causes across
  process, distribution and example boundaries.
- Keep the document preview's original Snapshot until confirmed consumption or
  closure; bound author-client diagnostics without retaining thrown objects.
  Buildcheck records a non-returning analyzer as failure. The native author
  sources compile in an independent module using only public dependencies.
- **Breaking:** replace `runner.Dial` with `runner.NewClient(socket)` returning
  `(*Client, error)`. Construction validates the static socket path; operations
  still validate the current authority and establish their own connection.
  Internal unit instances are no longer exported as `frame.Instance`.
- **Breaking:** runner launch returns `LaunchResult`, preserving the original
  invocation's nondispatch evidence separately from the runner's observation.
  Durable `NotCreated` receipts settle definite refusals without consuming an
  active-attempt slot. `Exited` still requires the original child Wait. Receipt
  admission shares the observation state rules, including custom Runner results.
  Control responses use operation-specific result variants and explicit true
  acknowledgments. Runner journal version 3 requires fresh development state;
  no old-protocol adapter or persisted-state migration is included.

- Preserve original ownership across interrupted installation persistence,
  browser Snapshot capture, copied Go handles, and uncertain preview requests.
  Installation callback interruption requires recovery; an incomplete Snapshot
  cannot be replayed as a successful capture.
- Scoped `StartUnit` handles require the instance's original start grant.
  Installation-scoped service providers remain shareable, but an eager
  installation activation cannot become a scoped root by acquiring a new handle.
- Capture use-owner identities and SDK declarations once at admission. Node
  method admission returns the captured input, output or chunk that was actually
  validated, and callers transmit that value. The old void-returning method
  validators are removed.
- Keep Lifetime failure diagnostics bounded even when inspecting a thrown value
  fails. Browser execution and dynamic publication lifecycles have concrete
  owners instead of externally advanced mutable records.
- Canonicalize empty binding unit roots, preserve exact wide-integer values in
  generated TypeScript, and reject conflicting generated type names. Typed local
  process calls reject cancellation before dispatching handler effects.

- Add `mcp.NewTransport` and `mcp.Transport` so a custom `process.Protocol` can
  connect its own MCP client through the frame admission and write
  cancellation that `mcp.Tools` and `mcp.ManagedProtocol` use. The transport
  rejects a missing channel or a non-positive frame budget with `frame.ErrInvalid`.
- `@frame/sdk/browser` accepts a control endpoint or module lease URL only when
  it is potentially trustworthy: HTTPS or HTTP to a loopback host, plus `file:`
  and `data:` for module leases. Plain HTTP to any other host is refused, since
  it would expose the realm credential or let the network replace module code
  that the approved digest cannot verify.
- Cancel a queued MCP write without sending it. Canceling an active write closes
  the connection, so `process/mcp` no longer wraps SDK connections to provide
  that itself. Frame admission, strict JSON and the outbound frame budget are
  unchanged.
- `make check` and CI run golangci-lint with `.golangci.yml`: errcheck, govet,
  ineffassign, staticcheck and unused. An ignored write, sync or commit error now
  fails the build; closing a read handle and test cleanup follow the
  std-error-handling convention.

### Upgrade from v0.1.1

- Upgrade the Go module, SDK tarball, Host and runner together, and regenerate
  application contracts and browser control declarations.
- Handle the error returned by `Candidate.Metadata`. Replace `runner.Dial` with
  `runner.NewClient(socket)` and handle its construction error. Use the returned
  `LaunchResult` to distinguish definite refusal from execution observations.
- Implement `ExecutionProtection.SettleUse` in place of `ReleaseUse`; settlement
  must prove release or non-commit after the original approval callback ends.
- Accept the `sqlite.Owner` value returned by `Store.Owner`, move installation
  projections to `OwnerSchema.ProjectInstallation`, and use `*sqlite.Database`
  rather than `*sql.DB` with the standalone transaction helpers.
- Remove `ExportValue.Durable`. Drivers with a remote Go representation implement
  `ExportValidator` against the original instance and export identity. The
  internal `frame.Instance` aggregate is no longer exported.
- Use `Use.Enter` before native work that retains a Use's resources; entering its
  Lifetime alone does not validate the Use's original grant.
- The private Host schema and runner journal require fresh state. Stop existing
  executions through their original owners before switching state directories.
  No automatic persisted-state migration or old-protocol adapter is included.
  See [SQLite](sdk/go/sqlite/README.md) and [runner](internal/runner/README.md) contracts.

## v0.1.1 — 2026-11-05

- Dispose the original SQLite connection when BEGIN is not acknowledged, so
  cancellation before BEGIN cannot introduce a spurious rollback failure.
- Preserve both cancellation and the caller's original cause when transaction
  admission fails. A BEGIN that ran before its acknowledgement was lost is
  settled by closing that same connection before further operations can proceed.
- Keep existing commit uncertainty, rollback failure and retained connection
  cleanup guarantees. There are no storage or wire format changes from v0.1.0.

## v0.1.0 — 2026-11-05

Frame v0.1.0 consolidates the TypeScript SDK and strengthens exact binding,
resource retirement and durable settlement across native, process and browser
execution. It contains breaking changes from v0.0.1.

### Added and improved

- One `@frame/sdk` artifact with native, browser, Node, React, lifetime, exact JSON
  and protocol entry points.
- Optional MCP adapters for approved standard tools and managed plugin contracts,
  carrying the original command identity and preserving uncertain outcomes.
- Original-owner cleanup across delegated Uses, preparation, streams, callbacks,
  runner attachments and late exit evidence. Work handle copies complete the same
  admitted interval.
- Durable receipt reservations, encoded proof capacity admission and integrity
  checks before protected state can advance.
- Exact typed JSON codecs and generated Go/TypeScript projections, including
  custom codec models, independent schema scopes and recursive references.
- Generated executable browser response validation, deterministic control JSON,
  bounded immutable Node schema capture and shared portable format semantics.
- Cached archive path, permission and executable validation, plus retained runner
  shutdown that advances its original process after storage recovers.

### Upgrade from v0.0.1

- Upgrade the Host, SDK, runner and plugin implementations together. The private
  runner attachment protocol, process invocation values and durable proof formats
  have changed.
- Replace `@frame/browser`, `@frame/node` and `@frame/react` imports with
  `@frame/sdk/browser`, `@frame/sdk/node` and `@frame/sdk/react`. Install the single
  release tarball in place of the four v0.0.1 tarballs.
- Move Go imports from `control` and `control/host` to `browser`, `runner` to
  `process/runner`, `contractgen` to `contractgen`, and `integrity` and
  `jsonvalue` to `value` under `github.com/Tangerg/frame`.
- Process services accept `frame.Invocation`. Use `NewQueryInvocation` for
  queries and `NewCommandInvocation` with the original business command ID for
  commands; typed members provide `Query` and `Command` calls.
- Prepare a native publication once with `Host.PreparePublication` and retain that
  request for `Host.Publish` retries. Browser withdrawal addresses its original
  publication identity.
- Regenerate contracts and control declarations. Typed JSON admission rejects
  representations that cannot consume their advertised schema; use `value.Number`
  for exact numbers and explicit codec models for custom encodings.
- Use fresh development databases and runner state for the changed private
  formats. Automatic database migration is not provided. See the
  [architecture](https://github.com/Tangerg/frame/blob/v0.1.0/docs/architecture.md)
  and [contract changes](https://github.com/Tangerg/frame/blob/v0.1.0/docs/audit-2026-11-04.md#intentional-contract-changes).

### Install

```sh
go get github.com/Tangerg/frame@v0.1.0
go install github.com/Tangerg/frame/cmd/frame@v0.1.0
go install github.com/Tangerg/frame/cmd/frame-runner@v0.1.0
```

Download `frame-sdk-0.1.0.tgz` from this release, then run:

```sh
npm install ./frame-sdk-0.1.0.tgz
```

The Go module requires Go 1.27.3 or newer. SDK development and Node execution
require Node 24 or newer; the optional React entry targets React 19. Managed
runner execution requires a supported Unix filesystem and local sockets.
