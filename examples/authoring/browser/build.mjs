import { mkdir, readFile, writeFile } from "node:fs/promises";
import { fileURLToPath, pathToFileURL } from "node:url";
import { join, resolve } from "node:path";
import { build } from "vite";

const directory = fileURLToPath(new URL(".", import.meta.url));
const [outputDirectory, ...extra] = process.argv.slice(2);
if (extra.length !== 0) throw new Error("build accepts one output directory");
const output = outputDirectory
  ? resolve(outputDirectory)
  : join(directory, "dist");
await mkdir(output, { recursive: true });
for (const [entry, file] of [
  ["plugins.ts", "plugin.mjs"],
  ["client.ts", "client.mjs"],
]) {
  await build({
    root: directory,
    configFile: false,
    logLevel: "warn",
    build: {
      emptyOutDir: false,
      outDir: output,
      minify: false,
      lib: {
        entry: join(directory, "src", entry),
        formats: ["es"],
        fileName: () => file,
      },
    },
  });
}
const { units } = await import(pathToFileURL(join(output, "plugin.mjs")).href);
const { name, version } = JSON.parse(
  await readFile(join(directory, "package.json"), "utf8"),
);
const manifest = {
  package: name,
  version,
  artifacts: [{ path: "plugin.mjs" }],
  units: units.map((unit) => ({
    id: unit.id,
    profile: "browser-js",
    module: { entry: "plugin.mjs" },
    imports: Object.entries(unit.imports).map(([slot, contract]) => ({
      slot,
      contract: "contract" in contract ? contract.contract.ref : contract.ref,
      optional: "optional" in contract && contract.optional,
    })),
    exports: Object.entries(unit.exports).map(([name, contract]) => ({
      name,
      contract: contract.ref,
    })),
  })),
};
await writeFile(
  join(output, "manifest.json"),
  JSON.stringify(manifest, null, 2) + "\n",
);
