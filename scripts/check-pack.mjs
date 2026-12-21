import { execFileSync } from "node:child_process";
import { access, copyFile, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const directory = await mkdtemp(join(tmpdir(), "frame-package-consumer-"));
const npm = (args, cwd = directory) =>
  execFileSync(process.execPath, [process.env.npm_execpath, ...args], {
    cwd,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "inherit"],
  });
const readJSON = async (path) => JSON.parse(await readFile(path, "utf8"));

const consumers = join(root, "scripts/testdata");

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
    ["--noEmit", "--strict", "--target", "ES2022", "--module", "NodeNext", ...programs],
    { cwd: directory, stdio: "inherit" },
  );
}

function pack(workspace) {
  const archive = npm(["pack", "--ignore-scripts", "--silent", "--pack-destination", directory], join(root, workspace));
  return "file:" + archive.trim();
}

async function install(manifest, minimal, full, excluded, optional) {
  await writeFile(join(directory, "package.json"), JSON.stringify(manifest));
  const options = ["--ignore-scripts", "--no-audit", "--no-fund"];
  const include = ["--include=dev", "--include=optional", "--include=peer"];
  npm(["install", "--package-lock-only", ...options, ...include]);
  npm(["ci", ...options, "--omit=dev", "--omit=optional", "--omit=peer"]);
  await check(minimal, [...excluded, ...optional, ...Object.keys(manifest.devDependencies)]);
  npm(["ci", ...options, ...include]);
  await check(full, excluded);
}

try {
  const sdk = await readJSON(join(root, "sdk/typescript/package.json"));
  const runtime = await readJSON(join(root, "runtime/typescript/package.json"));
  const project = await readJSON(join(root, "package.json"));
  const dependencies = (names) => Object.fromEntries(names.map((name) => [name, project.devDependencies[name]]));
  const optional = Object.keys(sdk.optionalDependencies);
  const manifest = {
    name: "frame-external-consumer",
    version: "1.0.0",
    private: true,
    type: "module",
    dependencies: { [sdk.name]: pack("sdk/typescript") },
    devDependencies: dependencies(["react", "@types/react"]),
  };
  await copyFile(join(consumers, "duplex.json"), join(directory, "service.json"));
  await install(manifest, ["minimal.mts"], ["minimal.mts", "full.mts"], [runtime.name, "react-dom"], optional);
  console.log("Installed SDK passed standalone browser, Node and React author checks.");

  manifest.dependencies[runtime.name] = pack("runtime/typescript");
  Object.assign(manifest.devDependencies, dependencies(["react-dom", "@types/react-dom"]));
  await install(manifest, ["browser.mts"], ["browser.mts", "react.mts"], [], optional);
  console.log("Installed runtime passed browser and React host checks with the published SDK.");
} finally {
  await rm(directory, { recursive: true, force: true });
}
