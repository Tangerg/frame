# Build check

This Go application checks a text and formats it. Plugins do all steps:

| Point | What the application does with the providers |
| --- | --- |
| Compiler passes | Runs all of them in order. |
| Analyzers | Runs all of them at the same time and waits for all. The check fails if a required one fails. The failure of an optional one is only reported. |
| Formatters | Uses the one with the highest priority. |
| Around | Runs each around the whole check. It must call the check exactly once. |

```sh
printf '  TODO example  \n' | go run ./examples/cmd/buildcheck
```

- One Snapshot contains all four points, so a check never mixes the plugins of two
  moments. See `Engine.Run` in [engine.go](engine.go).
- The result contains the formatted text as a patch. `Source.Apply` refuses a patch
  if the text has changed since the check.

[contracts.go](contracts.go) defines the points and [plugins.go](plugins.go) contains
the plugins. The [import policy](../authoring/importpolicy/README.md) is an analyzer
in a module of its own.

Run the tests with `go test -race ./examples/buildcheck`.
