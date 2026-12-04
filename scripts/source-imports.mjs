import { readFileSync } from "node:fs";
import { posix as path } from "node:path";
import { parsers } from "prettier/plugins/typescript";

const files = new Set(JSON.parse(readFileSync(0, "utf8")));
const sdkRoot = "sdk/typescript";
const sdk = JSON.parse(
  readFileSync(path.join(sdkRoot, "package.json"), "utf8"),
);
const { rootDir, outDir } = JSON.parse(
  readFileSync(path.join(sdkRoot, "tsconfig.build.json"), "utf8"),
).compilerOptions;

function resolve(source, specifier) {
  let base;
  if (specifier === sdk.name || specifier.startsWith(sdk.name + "/")) {
    const entry = sdk.exports["." + specifier.slice(sdk.name.length)];
    if (!entry) throw new Error(`${source}: unknown SDK export ${specifier}`);
    base = path.join(sdkRoot, rootDir, path.relative(outDir, entry.import));
  } else if (specifier.startsWith(".")) {
    base = path.join(path.dirname(source), specifier);
    if (/\.(json|css)$/.test(base)) return;
  } else {
    return;
  }

  if (files.has(base)) return base;
  const stem = base.replace(/\.m?js$/, "");
  const suffixes = base.endsWith(".mjs")
    ? [".mts"]
    : [".ts", ".tsx", ".js", ".mjs", "/index.ts"];
  const sourceFile = suffixes
    .map((suffix) => stem + suffix)
    .find((file) => files.has(file));
  if (!sourceFile && !specifier.startsWith("."))
    throw new Error(`${source}: missing source for SDK export ${specifier}`);
  return sourceFile ?? base;
}

const moduleNodes = new Set([
  "ImportDeclaration",
  "ExportNamedDeclaration",
  "ExportAllDeclaration",
  "ImportExpression",
  "TSImportType",
]);
const graph = {};
for (const file of files) {
  const targets = new Set();
  function visit(node) {
    if (!node || typeof node !== "object") return;
    if (moduleNodes.has(node.type) && typeof node.source?.value === "string") {
      const target = resolve(file, node.source.value);
      if (target) targets.add(target);
    }
    for (const child of Object.values(node)) visit(child);
  }
  visit(
    await parsers.typescript.parse(readFileSync(file, "utf8"), {
      filepath: file,
    }),
  );
  graph[file] = [...targets];
}
process.stdout.write(JSON.stringify(graph));
