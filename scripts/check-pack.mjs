import { execFileSync } from "node:child_process";
import { access, copyFile, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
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

try {
  npm(["pack", "--ignore-scripts", "--silent", "--pack-destination", directory], join(root, "sdk/typescript"));
  const [filename] = await readdir(directory);
  const sdk = await readJSON(join(root, "sdk/typescript/package.json"));
  const project = await readJSON(join(root, "package.json"));
  const manifest = {
    name: "frame-external-consumer",
    version: "1.0.0",
    private: true,
    type: "module",
    dependencies: { [sdk.name]: "file:" + filename },
    devDependencies: Object.fromEntries(
      ["react", "react-dom", "@types/react", "@types/react-dom"].map((name) => [name, project.devDependencies[name]]),
    ),
  };
  await writeFile(join(directory, "package.json"), JSON.stringify(manifest));
  // Resolve the tarball as an independent consumer, including its own
  // transitive versions, before reusing that lock for both installations.
  const options = ["--ignore-scripts", "--no-audit", "--no-fund"];
  npm(["install", "--package-lock-only", ...options, "--include=dev", "--include=optional", "--include=peer"]);
  const install = ["ci", ...options];
  npm([...install, "--omit=dev", "--omit=optional", "--omit=peer"]);
  await check(["minimal.mts"], [...Object.keys(sdk.optionalDependencies), ...Object.keys(sdk.peerDependencies)]);
  npm([...install, "--include=dev", "--include=optional", "--include=peer"]);
  await copyFile(join(root, "scripts/testdata/duplex.json"), join(directory, "service.json"));
  await check(["minimal.mts", "full.mts"]);
  console.log("Installed SDK tarball passed minimal browser and full Node/React consumer checks.");
} finally {
  await rm(directory, { recursive: true, force: true });
}
