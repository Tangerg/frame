# Contract tools

Package `contractgen` generates Go and TypeScript types from a published portable
contract, and compares two versions of a contract. The command `frame contract`
does the same.

## Generate types

```sh
frame contract --feature counter.json --out "" \
  --ts src/contracts \
  --go-out counter/types.go --go-package counter
```

| Option | Meaning |
| --- | --- |
| `--feature` | The descriptor of the contract, or `-` for standard input. |
| `--ts` | The directory for `methods.generated.ts`. |
| `--go-out`, `--go-package`, `--go-prefix` | The Go file, whose name ends in `.go`, its package, and a prefix for its exported names. |
| `--out` | The directory for the descriptor, its schemas and a Markdown reference. The default is the current directory. An empty value writes none of them. |

In Go, call `Generate`. If your application publishes contracts in a format of its
own, `GenerateConfig.Decode` converts them. `TypeScriptDeclarations` returns only
the TypeScript types.

| Schema | Go | TypeScript |
| --- | --- | --- |
| `number`, `integer` | `value.Number` | `JSONNumber` |
| `string` with a finite set of values | A string type with constants | A union of literals |
| Other `string`, also with a `format` | `string` | `string` |
| Object without additional members | A struct | An interface |
| Object with additional members | A map | An interface or a `Record` |
| Several types, or `null` | `value.JSON` | A union |

The types do not express every rule of a schema, for example the bounds of a
number. The contract checks each value when it is used.

## Compare two versions

```sh
frame contract diff --before published.json --after candidate.json
```

The report tells whether a caller of the first version can use the second one:

| Result | Meaning |
| --- | --- |
| `shape_compatible` | Every input that was valid is still valid, and every output that is now valid was valid before. |
| `needs_review` | The tool cannot decide this. |
| `breaking` | The caller can fail, for example because a method is gone. |

The report covers shapes, not behavior. A Host never replaces one version by
another: it connects an import only to a contract with the same digest.
