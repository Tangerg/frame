// Verify an external consumer of the committed candidate.
import { execFileSync } from "node:child_process";
import {
  accessSync,
  chmodSync,
  constants,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

const { values: args } = parseArgs({ options: { "managed-go": { type: "boolean", default: false } } });
const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");

function output(command, argv, options = {}) {
  return execFileSync(command, argv, { encoding: "utf8", stdio: ["pipe", "pipe", "inherit"], ...options }).trim();
}

function run(command, argv, options = {}) {
  execFileSync(command, argv, { stdio: "inherit", ...options });
}

const git = (...argv) => output("git", argv, { cwd: root });

const commit = git("rev-parse", "HEAD");
const version = "v" + JSON.parse(git("show", commit + ":sdk/typescript/package.json")).version;

const manifest = git("show", commit + ":go.mod") + "\n";
const module = /^module (\S+)$/m.exec(manifest)[1];
const toolchain = /^go ([\d.]+)$/m.exec(manifest)[1];
const escaped = module.replace(/[A-Z]/g, (letter) => "!" + letter.toLowerCase());

const temp = mkdtempSync(join(tmpdir(), "frame-go-consumer-"));
try {
  verify(temp);
} finally {
  removeTree(temp);
}

// The Go module cache leaves its directories read-only.
function removeTree(path) {
  for (const entry of readdirSync(path, { recursive: true, withFileTypes: true }))
    if (entry.isDirectory()) chmodSync(join(entry.parentPath, entry.name), 0o755);
  rmSync(path, { recursive: true, force: true });
}

function installFixture(consumer, source) {
  writeFileSync(
    join(consumer, source),
    execFileSync("git", ["show", `${commit}:scripts/testdata/${source}`], { cwd: root }),
  );
}

function verify(temp) {
  const proxy = join(temp, "proxy");
  stageCandidate(proxy);
  const consumer = join(temp, "consumer");
  mkdirSync(consumer);
  const dependency = `go ${toolchain}\n\nrequire ${module} ${version}\n`;
  writeFileSync(join(consumer, "go.mod"), "module example.org/editor\n\n" + dependency);
  const env = consumerEnvironment(temp, proxy);
  const binaries = join(temp, "bin");
  const commandEnv = { ...env, GOBIN: binaries };
  const suffix = output("go", ["env", "GOEXE"], { cwd: consumer, env });
  const commands = installCommands(consumer, commandEnv, binaries, suffix);
  const origin = `committed candidate ${commit.slice(0, 12)}`;
  if (args["managed-go"]) {
    verifyManagedGo(consumer, env, commands, join(binaries, "editor-worker" + suffix));
    console.log(
      `Verified ${module}@${version} from ${origin} with installed managed Go execution and original recovery.`,
    );
    return;
  }
  verifyAuthorProjects(temp, consumer, env, commandEnv, commands, dependency);
  console.log(
    `Verified ${module}@${version} from ${origin} with an external host, installed commands and both native author projects.`,
  );
}

function stageCandidate(proxy) {
  const versions = join(proxy, escaped, "@v");
  mkdirSync(versions, { recursive: true });
  const prefix = join(versions, version);
  writeFileSync(prefix + ".mod", manifest);
  writeFileSync(
    prefix + ".info",
    JSON.stringify({ Version: version, Time: git("show", "-s", "--format=%cI", commit) }),
  );
  writeFileSync(join(versions, "list"), version + "\n");
  run("git", ["archive", "--format=zip", `--prefix=${module}@${version}/`, "--output=" + prefix + ".zip", commit], {
    cwd: root,
  });
}

function consumerEnvironment(temp, proxy) {
  return {
    ...process.env,
    GOWORK: "off",
    GONOPROXY: "none",
    GONOSUMDB: module,
    GOMODCACHE: join(temp, "modules"),
    GOPROXY: pathToFileURL(proxy).href + "," + (process.env.GOPROXY ?? "https://proxy.golang.org"),
  };
}

function installCommands(consumer, commandEnv, binaries, suffix) {
  const names = args["managed-go"]
    ? ["frame-runner"]
    : ["frame", "frame-runner", "framedev", "authorhost", "buildcheck", "document", "remote-inspector"];
  const packages = args["managed-go"] ? ["cmd/frame-runner"] : ["cmd/...", "examples/cmd/..."];
  run("go", ["install", ...packages.map((pkg) => `${module}/${pkg}@${version}`)], { cwd: consumer, env: commandEnv });
  const commands = Object.fromEntries(names.map((name) => [name, join(binaries, name + suffix)]));
  for (const [name, path] of Object.entries(commands)) {
    try {
      if (!statSync(path).isFile()) throw new Error("not a file");
      accessSync(path, constants.X_OK);
    } catch {
      throw new Error(`installed command is missing or is not executable: ${name}`);
    }
  }
  return commands;
}

function verifyPluginDependencies(cwd, env, ...target) {
  const dependencies = output("go", ["list", "-mod=mod", "-deps", ...target], { cwd, env }).split("\n");
  const forbidden = dependencies.filter(
    (name) =>
      name === "modernc.org/sqlite" ||
      name === module + "/internal/runner" ||
      name.startsWith(module + "/runtime/") ||
      name.startsWith(module + "/examples/"),
  );
  if (forbidden.length) throw new Error(`plugin imports host dependencies: ${forbidden.join(", ")}`);
}

function verifyManagedGo(consumer, env, commands, worker) {
  installFixture(consumer, "managed_go_test.go");
  const workerSource = "managed_worker_test.go";
  installFixture(consumer, workerSource);
  verifyPluginDependencies(consumer, env, "-test", workerSource);
  run("go", ["test", "-mod=mod", "-c", "-o", worker, workerSource], { cwd: consumer, env });
  run("go", ["test", "-mod=mod", "-count=1", "-v", "-run", "^TestInstalledManagedGo$", "."], {
    cwd: consumer,
    env: { ...env, FRAME_INSTALLED_RUNNER: commands["frame-runner"], FRAME_INSTALLED_GO_WORKER: worker },
  });
}

function verifyAuthorProjects(temp, consumer, env, commandEnv, commands, dependency) {
  verifyPluginDependencies(consumer, env, "-test", module + "/sdk/go/...");
  installFixture(consumer, "consumer_test.go");
  run("go", ["test", "-mod=mod", "-count=1", "./..."], { cwd: consumer, env });
  JSON.parse(output(commands.buildcheck, ["-apply"], { input: "  TODO artifact  \n", cwd: consumer, env: commandEnv }));
  const state = join(temp, "unopened-state");
  const projection = join(temp, "api.ts");
  run(commands.document, ["-command", "generate", "-out", projection, "-state", state], {
    cwd: consumer,
    env: commandEnv,
  });
  if (existsSync(state) || !existsSync(projection))
    throw new Error("published document generator opened application state");
  const scaffold = join(temp, "authored-project");
  run(commands.frame, ["new", "--out", scaffold, "--module", "example.org/authored", "--version", version], {
    cwd: consumer,
    env: commandEnv,
  });
  // The integration test embeds a real Host. The authored plugin must stand alone.
  verifyPluginDependencies(scaffold, env, ".");
  const dependencies = output("go", ["list", "-deps", "-test", "-mod=mod", "."], { cwd: scaffold, env }).split("\n");
  if (
    dependencies.includes("modernc.org/sqlite") ||
    dependencies.some((name) => name.startsWith(module + "/examples/"))
  )
    throw new Error("the generated native project depends on a sample application or its storage");
  run("go", ["test", "-mod=mod", "-count=1", "./..."], { cwd: scaffold, env });
  const moduleSource = output("go", ["list", "-m", "-f", "{{.Dir}}", module], { cwd: consumer, env });
  const policy = join(temp, "import-policy");
  mkdirSync(policy);
  writeFileSync(join(policy, "go.mod"), "module example.org/importpolicy\n\n" + dependency);
  const policySource = join(moduleSource, "examples/authoring/importpolicy");
  for (const name of readdirSync(policySource).filter((name) => name.endsWith(".go")))
    copyFileSync(join(policySource, name), join(policy, name));
  run("go", ["test", "-mod=mod", "-count=1", "-v", "."], { cwd: policy, env });
}
