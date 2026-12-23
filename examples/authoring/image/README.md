# PNG inspector

This browser unit reads the width and height of a PNG image. The example shows a
project outside this repository that has a contract of its own and uses the packed
npm packages.

Create the project and run it with [`framedev`](../../../cmd/framedev/README.md). You
need Go, npm and a Node version that `engines.node` in the
[SDK manifest](../../../sdk/typescript/package.json) allows:

```sh
npm ci
npm run build
go install ./cmd/framedev
node examples/authoring/development/project.mjs examples/authoring/image ../png-inspector
npm pack ./sdk/typescript --pack-destination ../png-inspector
npm pack ./runtime/typescript --pack-destination ../png-inspector
cd ../png-inspector
npm install ./frame-sdk-*.tgz ./frame-runtime-*.tgz
framedev
```

The first `callable` result contains the size of `src/assets/sample.png`, 3 by 2
pixels. Change `src/plugins.ts` and save to replace the unit.

| File | Contents |
| --- | --- |
| `src/plugins.ts` | The unit. |
| `src/client.ts` | The page: it prepares the unit and sends the query. |
| `generate.go` | Writes the contract to `src/contracts.generated.ts` and `src/development-contracts.json`. Run `go generate ./examples/authoring/image` after a change. |
