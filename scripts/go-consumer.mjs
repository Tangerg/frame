// Verify an external consumer of the committed candidate or its public release.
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
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

const usage = (message) => {
  console.error(`go-consumer: ${message}`);
  process.exit(2);
};

const { values: args } = parseArgs({
  options: {
    proxy: { type: "string" },
    version: { type: "string" },
    public: { type: "boolean", default: false },
    development: { type: "boolean", default: false },
    "managed-go": { type: "boolean", default: false },
    "published-sdk": { type: "string" },
  },
});
const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");

function output(command, argv, options = {}) {
  return execFileSync(command, argv, { encoding: "utf8", stdio: ["pipe", "pipe", "inherit"], ...options }).trim();
}

function run(command, argv, options = {}) {
  execFileSync(command, argv, { stdio: "inherit", ...options });
}

const git = (...argv) => output("git", argv, { cwd: root });

if (args.development && args["managed-go"]) usage("--development and --managed-go are exclusive");
const commit = git("rev-parse", "HEAD");
const releaseVersion = "v" + JSON.parse(git("show", commit + ":sdk/typescript/package.json")).version;
const version = args.version ?? releaseVersion;
if (!/^v0\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/.test(version)) usage("expected a v0 semantic version");
if (args.public && (args.proxy || version !== releaseVersion))
  usage("public consumption requires the checked-out release version and no local proxy");
if (args.public && git("rev-parse", "refs/tags/" + version + "^{commit}") !== commit)
  usage("public consumption requires HEAD at the exact published tag");
if ((args["published-sdk"] !== undefined) !== (args.public && args.development))
  usage("--published-sdk is required exactly for --public --development");
const destination = args.proxy ? resolve(args.proxy) : undefined;
if (destination && existsSync(destination)) usage("--proxy requires a new directory for the verified candidate");

const manifest = git("show", commit + ":go.mod") + "\n";
const module = /^module (\S+)$/m.exec(manifest)[1];
const toolchain = /^go ([\d.]+)$/m.exec(manifest)[1];
const escaped = module.replace(/[A-Z]/g, (letter) => "!" + letter.toLowerCase());
const archivePrefix = `${module}@${version}/`;

if (destination) mkdirSync(dirname(destination), { recursive: true });
const temp = mkdtempSync(join(destination ? dirname(destination) : tmpdir(), "frame-go-consumer-"));
try {
  verify(temp);
  // Only a completed verification publishes the candidate proxy.
  if (destination) renameSync(join(temp, "proxy"), destination);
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
  if (!args.public) stageCandidate(proxy);
  const consumer = join(temp, "consumer");
  mkdirSync(consumer);
  const dependency = `go ${toolchain}\n\nrequire ${module} ${version}\n`;
  writeFileSync(join(consumer, "go.mod"), "module example.org/editor\n\n" + dependency);
  const env = consumerEnvironment(temp, proxy);
  const binaries = join(temp, "bin");
  const commandEnv = { ...env, GOBIN: binaries };
  const suffix = output("go", ["env", "GOEXE"], { cwd: consumer, env });
  const commands = installCommands(consumer, commandEnv, binaries, suffix);
  const origin = args.public ? "public proxy" : `committed candidate ${commit.slice(0, 12)}`;
  if (args["managed-go"]) {
    verifyManagedGo(consumer, env, commands, join(binaries, "editor-worker" + suffix));
    console.log(
      `Verified ${module}@${version} from ${origin} with installed managed Go execution and original recovery.`,
    );
    return;
  }
  verifyAuthorProjects(temp, consumer, env, commandEnv, commands, dependency);
  if (args.development) verifyDevelopment(temp, consumer, env, commands);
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
  run("git", ["archive", "--format=zip", "--prefix=" + archivePrefix, "--output=" + prefix + ".zip", commit], {
    cwd: root,
  });
}

function consumerEnvironment(temp, proxy) {
  const env = {
    ...process.env,
    GOWORK: "off",
    GONOPROXY: "none",
    GONOSUMDB: module,
    GOMODCACHE: join(temp, "modules"),
    GOPROXY: pathToFileURL(proxy).href + "," + (process.env.GOPROXY ?? "https://proxy.golang.org"),
  };
  if (!args.public) return env;
  return {
    ...env,
    GOENV: "off",
    GOFLAGS: "",
    GOPROXY: "https://proxy.golang.org",
    GONOSUMDB: "none",
    GOPRIVATE: "none",
    GOSUMDB: "sum.golang.org",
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

function verifyManagedGo(consumer, env, commands, worker) {
  installFixture(consumer, "managed_go_test.go");
  const workerSource = "managed_worker_test.go";
  installFixture(consumer, workerSource);
  const dependencies = output("go", ["list", "-mod=mod", "-test", "-deps", workerSource], { cwd: consumer, env }).split(
    "\n",
  );
  if (dependencies.includes("modernc.org/sqlite") || dependencies.includes(module + "/internal/runner"))
    throw new Error("the standalone plugin SDK pulled in host execution or storage");
  run("go", ["test", "-mod=mod", "-c", "-o", worker, workerSource], { cwd: consumer, env });
  run("go", ["test", "-mod=mod", "-count=1", "-v", "-run", "^TestInstalledManagedGo$", "."], {
    cwd: consumer,
    env: { ...env, FRAME_INSTALLED_RUNNER: commands["frame-runner"], FRAME_INSTALLED_GO_WORKER: worker },
  });
}

function verifyAuthorProjects(temp, consumer, env, commandEnv, commands, dependency) {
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

function verifyDevelopment(temp, consumer, env, commands) {
  const snapshot = join(temp, "development");
  mkdirSync(snapshot);
  const archive = join(temp, "source.tar");
  run("git", ["archive", "--format=tar", "--prefix=" + archivePrefix, "--output=" + archive, commit], { cwd: root });
  run("tar", ["-xf", archive, "-C", snapshot]);
  const source = join(snapshot, archivePrefix);
  const development = { ...env, FRAME_DEV_BINARY: commands.framedev };
  if (args["published-sdk"] === undefined) {
    delete development.FRAME_DEV_SDK_ARCHIVE;
    run("npm", ["ci"], { cwd: source, env: development });
    run("npm", ["run", "build"], { cwd: source, env: development });
  } else {
    development.FRAME_DEV_SDK_ARCHIVE = resolve(args["published-sdk"]);
  }
  const workflow = join(source, "examples/authoring/development");
  run("node", ["--test", join(workflow, "workflow.test.mjs"), join(workflow, "process.test.mjs")], {
    cwd: consumer,
    env: development,
  });
}
