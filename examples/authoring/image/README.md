# PNG metadata author

This author uses the TypeScript SDK to inspect the dimensions in a PNG
header. The project owns its `image.inspectors` Point, the PNG Unit and its
read-only query. The Go generator projects the same exact declaration into the
Host registration and the TypeScript client.

From the source repository root, with the Node version declared by
[the SDK manifest](../../../sdk/typescript/package.json) and the Go version in `go.mod`:

```sh
npm ci
npm run build
GOWORK=off go install ./cmd/framedev
work=$(mktemp -d)
sdk=$(npm pack ./sdk/typescript --silent --pack-destination "$work")
runtime=$(npm pack ./runtime/typescript --silent --pack-destination "$work")
node examples/authoring/development/project.mjs examples/authoring/image "$work/author"
cd "$work/author"
npm install "$work/$sdk" "$work/$runtime"
"$(go env GOPATH)/bin/framedev" -realm realm.mjs
```

The first `callable` result reports width 3 and height 2 from
`src/assets/sample.png`. Edit the Unit in `src/plugins.ts` and save to build and
activate a replacement. Type `query` to read the current image, `status` to inspect
the original update and `quit` to join the original Runtime and close the Host.
The inspector reads dimensions and leaves pixel decoding to image consumers.

Set `FRAME_CHROME_EXECUTABLE` to an absolute Chromium path to run the same
client in a browser. Regenerate the contract projections with
`GOWORK=off go generate ./examples/authoring/image` in the source repository.
