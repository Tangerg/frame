import { writeFile } from "node:fs/promises";
import sdk from "../sdk/typescript/package.json" with { type: "json" };
import runtime from "../runtime/typescript/package.json" with { type: "json" };

runtime.version = sdk.version;
runtime.engines = sdk.engines;
runtime.peerDependencies[sdk.name] = sdk.version;
await writeFile(
  new URL("../runtime/typescript/package.json", import.meta.url),
  JSON.stringify(runtime, null, 2) + "\n",
);
