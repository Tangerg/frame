import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import {
  access,
  copyFile,
  mkdtemp,
  readFile,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const args = process.argv.slice(2);
if (args.length !== 0 && (args.length !== 2 || args[0] !== "--artifact"))
  throw new Error("usage: check-pack.mjs [--artifact downloaded-sdk.tgz]");
const directory = await mkdtemp(join(tmpdir(), "frame-package-consumer-"));
const npm = (args, cwd = directory) =>
  execFileSync(process.execPath, [process.env.npm_execpath, ...args], {
    cwd,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "inherit"],
  });
const readJSON = async (path) => JSON.parse(await readFile(path, "utf8"));
const writeJSON = (path, value) => writeFile(path, JSON.stringify(value));

const consumers = join(root, "scripts/pack-consumer");

// Each consumer program runs as an installed author would run it, and the
// same file is type-checked against the published declarations.
async function check(programs, excluded = []) {
  for (const name of excluded) {
    try {
      await access(join(directory, "node_modules", name));
    } catch (error) {
      if (error.code === "ENOENT") continue;
      throw error;
    }
    throw new Error("minimal consumer installed " + name);
  }
  for (const program of programs) {
    await copyFile(join(consumers, program), join(directory, program));
    execFileSync(process.execPath, [program], { cwd: directory });
  }
  execFileSync(
    join(root, "node_modules/.bin/tsc"),
    [
      "--noEmit",
      "--strict",
      "--target",
      "ES2022",
      "--module",
      "NodeNext",
      ...programs,
    ],
    { cwd: directory, stdio: "inherit" },
  );
}

try {
  const expected = await readJSON(join(root, "sdk/package.json"));
  let filename;
  if (args.length === 0) {
    const [packed] = JSON.parse(
      npm(
        ["pack", "--json", "--ignore-scripts", "--pack-destination", directory],
        join(root, "sdk"),
      ),
    );
    filename = packed.filename;
  } else {
    filename = "downloaded-sdk.tgz";
    await copyFile(resolve(args[1]), join(directory, filename));
  }
  const archive = join(directory, filename);
  const integrity =
    "sha512-" +
    createHash("sha512")
      .update(await readFile(archive))
      .digest("base64");
  const sdk = JSON.parse(
    execFileSync("tar", ["-xOzf", archive, "package/package.json"], {
      encoding: "utf8",
    }),
  );
  for (const key of [
    "name",
    "version",
    "type",
    "exports",
    "imports",
    "main",
    "types",
    "bin",
    "dependencies",
    "optionalDependencies",
    "peerDependencies",
    "peerDependenciesMeta",
    "bundledDependencies",
    "bundleDependencies",
    "engines",
    "os",
    "cpu",
    "libc",
  ]) {
    assert.deepStrictEqual(
      sdk[key],
      expected[key],
      "archive release manifest differs: " + key,
    );
  }
  const files = new Set(
    execFileSync("tar", ["-tzf", archive], { encoding: "utf8" })
      .trimEnd()
      .split("\n")
      .map((path) => path.replace(/^package\//, "./")),
  );
  for (const entry of Object.values(sdk.exports))
    for (const path of Object.values(entry))
      if (!files.has(path)) throw new Error("missing public entry " + path);

  const manifest = {
    name: "frame-external-consumer",
    version: "1.0.0",
    private: true,
    type: "module",
    dependencies: { [sdk.name]: "file:" + filename },
  };
  // Use exact registry artifacts from the development lock; a consumer has no
  // workspace links, source aliases or access to the repository's node_modules.
  const lock = await readJSON(join(root, "package-lock.json"));
  const packages = {
    "": manifest,
    ["node_modules/" + sdk.name]: {
      ...lock.packages.sdk,
      resolved: manifest.dependencies[sdk.name],
      integrity,
    },
  };
  function include(name) {
    const key = "node_modules/" + name;
    if (packages[key]) return;
    const entry = lock.packages[key];
    if (!entry || entry.link)
      throw new Error("missing external dependency " + name);
    packages[key] = entry;
    for (const child of Object.keys({
      ...entry.dependencies,
      ...entry.peerDependencies,
    }))
      include(child);
  }
  for (const name of Object.keys({
    ...sdk.dependencies,
    ...sdk.optionalDependencies,
    ...sdk.peerDependencies,
  }))
    include(name);
  manifest.devDependencies = {};
  for (const name of [
    "react",
    "react-dom",
    "@types/react",
    "@types/react-dom",
  ]) {
    include(name);
    manifest.devDependencies[name] =
      lock.packages["node_modules/" + name].version;
  }
  await writeJSON(join(directory, "package.json"), manifest);
  await writeJSON(join(directory, "package-lock.json"), {
    name: manifest.name,
    version: manifest.version,
    lockfileVersion: 3,
    requires: true,
    packages,
  });
  const install = ["ci", "--ignore-scripts", "--no-audit", "--no-fund"];
  npm([...install, "--omit=dev", "--omit=optional", "--omit=peer"]);
  const installed = await readJSON(
    join(directory, "node_modules", sdk.name, "package.json"),
  );
  if (installed.name !== sdk.name || installed.version !== sdk.version)
    throw new Error("installed SDK identity differs from the release manifest");
  if (!sdk.engines?.node || installed.engines?.node !== sdk.engines.node)
    throw new Error("published SDK is missing its Node support contract");
  await check(
    ["minimal.mts"],
    [
      ...Object.keys(sdk.optionalDependencies),
      ...Object.keys(sdk.peerDependencies),
    ],
  );
  npm([...install, "--include=dev", "--include=optional", "--include=peer"]);
  await copyFile(
    join(root, "conformance/duplex/service.json"),
    join(directory, "service.json"),
  );
  await check(["minimal.mts", "full.mts"]);
  console.log(
    "Installed SDK tarball passed minimal browser and full Node/React consumer checks.",
  );
} finally {
  await rm(directory, { recursive: true, force: true });
}
