import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { once } from "node:events";
import {
  appendFile,
  mkdir,
  mkdtemp,
  readFile,
  rename,
  rm,
  symlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { createServer } from "node:http";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import test from "node:test";
import { writeProject } from "./project.mjs";

const root = fileURLToPath(new URL("../../../", import.meta.url));
const authoring = fileURLToPath(new URL("../", import.meta.url));
const execute = promisify(execFile);
const readJSON = async (path) => JSON.parse(await readFile(path, "utf8"));
const chromium = process.env.FRAME_CHROME_EXECUTABLE;

async function installAuthor(work, project) {
  const author = join(work, "author");
  await writeProject(join(authoring, project, "src"), author);
  const archive = process.env.FRAME_DEV_SDK_ARCHIVE
    ? resolve(process.env.FRAME_DEV_SDK_ARCHIVE)
    : await packSDK(work);
  const manifestPath = join(author, "package.json");
  const manifest = await readJSON(manifestPath);
  const version = manifest.dependencies["@frame/sdk"];
  manifest.dependencies["@frame/sdk"] = "file:" + archive;
  await writeFile(manifestPath, JSON.stringify(manifest));
  await execute("npm", ["install", "--no-audit", "--no-fund"], { cwd: author });
  const lockfile = join(author, "package-lock.json");
  const pinned = (await readJSON(lockfile)).packages["node_modules/@frame/sdk"];
  const digest = createHash("sha512").update(await readFile(archive));
  assert.equal(pinned.version, version);
  assert.equal(pinned.integrity, "sha512-" + digest.digest("base64"));
  return author;
}

async function developmentBinary(work) {
  if (process.env.FRAME_DEV_BINARY) return process.env.FRAME_DEV_BINARY;
  const binary = join(work, "framedev");
  await execute("go", ["build", "-o", binary, "./cmd/framedev"], {
    cwd: root,
    env: { ...process.env, GOWORK: "off" },
  });
  return binary;
}

async function packSDK(work) {
  const { stdout } = await execute(
    "npm",
    ["pack", "--json", "--ignore-scripts", "--pack-destination", work],
    { cwd: join(root, "sdk") },
  );
  const [packed] = JSON.parse(stdout);
  return join(work, packed.filename);
}

test(
  `an independent packed SDK author completes the controlled development loop in ${chromium ? "Chromium" : "Node"}`,
  { timeout: 120000 },
  async (t) => {
    const work = await mkdtemp(join(tmpdir(), "frame-development-workflow-"));
    t.after(() => rm(work, { recursive: true, force: true }));
    let dependencyAvailable = false;
    let holdPreview = false;
    let holdBuild = false;
    const blockedPreviews = [];
    const blockedBuilds = [];
    const dependency = createServer((request, response) => {
      response.setHeader("Access-Control-Allow-Origin", "*");
      if (request.url === "/build") {
        if (holdBuild) blockedBuilds.push(response);
        else response.end();
        return;
      }
      if (request.url === "/preview") {
        if (holdPreview) {
          blockedPreviews.push(response);
          return;
        }
        response.end();
        return;
      }
      response.writeHead(dependencyAvailable ? 200 : 503);
      response.end();
    });
    const listening = once(dependency, "listening");
    dependency.listen(0, "127.0.0.1");
    await listening;
    t.after(
      () =>
        new Promise((resolve, reject) =>
          dependency.close((error) => (error ? reject(error) : resolve())),
        ),
    );
    const dependencyOrigin = `http://127.0.0.1:${dependency.address().port}`;
    const dependencyURL = `${dependencyOrigin}/availability`;
    const [binary, author] = await Promise.all([
      developmentBinary(work),
      installAuthor(work, "browser"),
    ]);
    const realm = join(author, "realm.mjs");
    await appendFile(
      join(author, "build.mjs"),
      `\nawait fetch(${JSON.stringify(dependencyOrigin + "/build")});\n`,
    );
    const sourcePath = join(author, "src", "plugins.ts");
    const original = await readFile(sourcePath, "utf8");
    const stagedSave = join(work, "editor-save");
    async function save(path, content) {
      // Each scenario supplies one complete save to the input watcher.
      await writeFile(stagedSave, content);
      await rename(stagedSave, path);
    }
    const host = spawn(
      binary,
      ["-author", author, "-realm", realm, "-state", join(work, "state")],
      { cwd: work, stdio: ["pipe", "pipe", "pipe"] },
    );
    const exited = once(host, "exit");
    let diagnostics = "";
    host.stderr.setEncoding("utf8").on("data", (chunk) => {
      diagnostics += chunk;
    });
    const events = [];
    const input = createInterface({ input: host.stdout });
    input.on("line", (line) => events.push(JSON.parse(line)));
    const terminal = (phase, after = 0) =>
      until(
        () =>
          events
            .slice(after)
            .find(
              (event) =>
                event.kind === "operation" &&
                event.operation?.phase === phase &&
                event.operation.complete,
            ),
        () => diagnostics,
      );
    const command = (text) => host.stdin.write(text + "\n");
    const observe = () => {
      const after = events.length;
      command("status");
      return until(
        () => events.slice(after).find(({ kind }) => kind === "status"),
        () => diagnostics,
      );
    };
    let completed = false;
    try {
      const first = await terminal("callable");
      assert.equal(first.operation.result.document.title, "Public author");
      assert.match(first.operation.observedInputs, /^[\da-f]{64}$/);
      assert.match(first.operation.clientDigest, /^[\da-f]{64}$/);
      const [{ stdout: npmVersion }, { stdout: platform }] = await Promise.all([
        execute("npm", ["--version"], { cwd: author }),
        execute("go", ["env", "GOHOSTOS", "GOHOSTARCH"]),
      ]);
      assert.deepEqual(first.operation.toolchain, {
        node: process.version,
        npm: npmVersion.trim(),
        platform: platform.trim().split(/\s+/).join("/"),
      });

      let after = events.length;
      command("reload");
      const same = await terminal("unchanged", after);
      assert.equal(same.operation.release, first.operation.release);
      assert.equal(
        same.operation.observedInputs,
        first.operation.observedInputs,
      );
      assert.equal(same.operation.clientDigest, first.operation.clientDigest);
      assert.equal(same.operation.originalInstances, undefined);
      assert.equal(
        events
          .slice(after)
          .some((event) =>
            ["draining", "retiring", "preparing"].includes(
              event.operation?.phase,
            ),
          ),
        false,
      );

      after = events.length;
      const lockfile = join(author, "package-lock.json");
      await save(lockfile, (await readFile(lockfile, "utf8")) + "\n");
      const lockEdit = await terminal("unchanged", after);
      assert.deepEqual(lockEdit.operation.toolchain, first.operation.toolchain);
      assert.notEqual(
        lockEdit.operation.observedInputs,
        same.operation.observedInputs,
      );
      assert.equal(lockEdit.operation.release, same.operation.release);
      assert.equal(
        lockEdit.operation.clientDigest,
        same.operation.clientDigest,
      );

      after = events.length;
      const clientPath = join(author, "src", "author", "connection.ts");
      const client = await readFile(clientPath, "utf8");
      const adjusted = client.replace(
        "the author project declares only same-Realm native imports",
        "the author example handles only same-Realm native imports",
      );
      assert.notEqual(adjusted, client);
      await save(clientPath, adjusted);
      const clientReload = await terminal("callable", after);
      assert.equal(clientReload.operation.release, first.operation.release);
      assert.notEqual(
        clientReload.operation.clientDigest,
        first.operation.clientDigest,
      );
      assert.equal(clientReload.operation.originalInstances, undefined);
      assert.ok(clientReload.operation.originalRealm);
      assert.equal(
        clientReload.operation.result.document.title,
        "Public author",
      );

      after = events.length;
      await save(sourcePath, original + "\nconst invalid syntax = ;\n");
      await terminal("build_failed", after);
      command("query");
      const preserved = await until(
        () => events.slice(after).find((event) => event.kind === "query"),
        () => diagnostics,
      );
      assert.equal(preserved.result.document.title, "Public author");

      after = events.length;
      const updated = original.replace(
        "title,\n        html:",
        'title: "Reloaded " + title,\n        html:',
      );
      assert.notEqual(updated, original);
      holdBuild = true;
      await save(sourcePath, updated.replace('"Reloaded "', '"First saved "'));
      const originalBuild = await until(
        () => blockedBuilds[0],
        () => diagnostics,
      );
      const statusAfter = events.length;
      const statusRequested = Date.now();
      command("status");
      const status = await until(
        () => events.slice(statusAfter).find((event) => event.operation),
        () => diagnostics,
      );
      assert.equal(status.kind, "status");
      const observedAt = Date.parse(status.observedAt);
      assert.ok(observedAt >= statusRequested && observedAt <= Date.now());
      assert.equal(status.operation.phase, "building");
      assert.equal(status.operation.complete, false);
      await save(sourcePath, updated);
      holdBuild = false;
      originalBuild.end();
      const firstSave = await terminal("callable", after);
      assert.equal(firstSave.operation.id, status.operation.id);
      assert.equal(
        firstSave.operation.result.document.title,
        "First saved Public author",
      );
      const second = await terminal("callable", events.indexOf(firstSave) + 1);
      assert.equal(
        second.operation.result.document.title,
        "Reloaded Public author",
      );
      assert.notEqual(second.operation.release, first.operation.release);
      assert.notEqual(
        second.operation.observedInputs,
        firstSave.operation.observedInputs,
      );
      assert.equal(second.operation.originalInstances.length, 3);
      assert.notEqual(
        second.operation.originalRealm,
        clientReload.operation.originalRealm,
      );
      const phases = events
        .slice(after)
        .filter((event) => event.operation?.id === second.operation.id)
        .map((event) => event.operation.phase);
      assert.deepEqual(phases.slice(0, 6), [
        "building",
        "updating",
        "draining",
        "retiring",
        "preparing",
        "callable",
      ]);
      const settled = await observe();
      const originalRealm = settled.diagnostics.realms.find(
        ({ id }) => id === second.operation.originalRealm,
      );
      assert.equal(originalRealm.wait.exitCode, 0);
      assert.ok(
        Date.parse(originalRealm.wait.observedAt) <=
          Date.parse(settled.observedAt),
      );
      const retired = settled.diagnostics.executions.filter(
        ({ realm }) => realm === originalRealm.id,
      );
      assert.deepEqual(
        retired.map(({ id }) => id).sort(),
        [...second.operation.originalInstances].sort(),
      );
      for (const execution of retired) {
        assert.equal(execution.state, "released");
        assert.ok(execution.exit.id);
        assert.ok(
          execution.recordedProofs.some(({ scope }) => scope === "execution"),
        );
      }
      const repeated = await observe();
      assert.deepEqual(
        repeated.diagnostics.realms.find(({ id }) => id === originalRealm.id),
        originalRealm,
      );
      assert.deepEqual(
        repeated.diagnostics.executions.filter(
          ({ realm }) => realm === originalRealm.id,
        ),
        retired,
      );

      after = events.length;
      const brokenPreparation = updated.replace(
        "setup(context) {\n    const read = context.imports.files;",
        `async setup(context) {\n    if (!(await fetch(${JSON.stringify(dependencyURL)})).ok) throw new Error("development setup dependency unavailable");\n    const read = context.imports.files;`,
      );
      assert.notEqual(brokenPreparation, updated);
      await save(sourcePath, brokenPreparation);
      const failed = await terminal("preparation_failed", after);
      assert.equal(
        events
          .slice(after)
          .some((event) => event.operation?.phase === "callable"),
        false,
      );
      command("query");
      await until(
        () =>
          events
            .slice(after)
            .find(
              (event) =>
                event.kind === "error" && event.error.includes("not callable"),
            ),
        () => diagnostics + "\n" + JSON.stringify(events.slice(after)),
      );

      after = events.length;
      dependencyAvailable = true;
      command("reload");
      const sameCandidate = await terminal("callable", after);
      assert.equal(sameCandidate.operation.release, failed.operation.release);
      assert.equal(
        sameCandidate.operation.result.document.title,
        "Reloaded Public author",
      );
      assert.equal(
        events
          .slice(after)
          .some((event) => event.operation?.phase === "unchanged"),
        false,
      );

      after = events.length;
      await save(
        sourcePath,
        updated
          .replace('"Reloaded " + title', '"Recovered " + title')
          .replace(
            "const document = await read(reference, signal);",
            `await fetch(${JSON.stringify(`${dependencyOrigin}/preview`)}, { signal });\n      const document = await read(reference, signal);`,
          ),
      );
      const recovered = await terminal("callable", after);
      assert.equal(
        recovered.operation.result.document.title,
        "Recovered Public author",
      );
      assert.equal(
        recovered.operation.originalInstances.some((id) =>
          second.operation.originalInstances.includes(id),
        ),
        false,
      );
      holdPreview = true;
      command("query");
      const originalPreview = await until(
        () => blockedPreviews[0],
        () => diagnostics,
      );
      const previewExited = once(originalPreview, "close");
      after = events.length;
      command("query");
      await until(
        () =>
          events
            .slice(after)
            .some((event) =>
              event.error?.includes("query already in progress"),
            ),
        () => diagnostics,
      );
      after = events.length;
      await save(
        sourcePath,
        updated.replace('"Reloaded " + title', '"Waiting " + title'),
      );
      const refused = await terminal("commit_failed", after);
      const blocked = await observe();
      assert.equal(blocked.operation.id, refused.operation.id);
      const { useConflict, instances, realms, uses } = blocked.diagnostics;
      assert.equal(useConflict.dependency.release, recovered.operation.release);
      const originalUse = uses.find(({ id }) => id === useConflict.id);
      assert.ok(originalUse.host);
      assert.equal(originalUse.host.close, undefined);
      assert.ok(originalUse.protection);
      assert.equal(originalUse.protection.hostRelease, undefined);
      assert.equal(originalUse.protection.realmExit, undefined);
      const converter = instances.find(
        ({ source }) => source.unitId === "converter",
      );
      const provider = instances.find(
        ({ source }) => source.unitId === "files",
      );
      assert.ok(provider.consumerInstances.includes(converter.id));
      assert.ok(converter.uses.includes(useConflict.id));
      assert.ok(
        realms.some(({ requests }) =>
          requests.some(({ method }) => method === "query"),
        ),
      );
      command("quit");
      const [code] = await exited;
      assert.equal(code, 0, diagnostics);
      await previewExited;
      assert.equal(blockedPreviews.length, 1);
      assert.equal(events.at(-1).kind, "closed");
      completed = true;
    } finally {
      for (const response of [...blockedPreviews, ...blockedBuilds])
        response.end();
      if (!completed && host.exitCode === null) {
        host.kill("SIGKILL");
        await exited;
      }
      input.close();
    }
  },
);

test(
  `an independent image author queries and replaces its inspector in ${chromium ? "Chromium" : "Node"}`,
  { timeout: 90000 },
  async (t) => {
    const work = await mkdtemp(join(tmpdir(), "frame-image-workflow-"));
    t.after(() => rm(work, { recursive: true, force: true }));
    const [binary, author] = await Promise.all([
      developmentBinary(work),
      installAuthor(work, "image"),
    ]);
    const shared = join(work, "shared");
    await mkdir(shared);
    await symlink(shared, join(author, "shared"), "junction");
    const axes = join(shared, "axes.ts");
    const axisSetting = (transpose) =>
      `export const transpose: boolean = ${transpose};\n`;
    await writeFile(axes, axisSetting(false));
    const manifestPath = join(author, "package.json");
    const manifest = await readJSON(manifestPath);
    manifest.framedev = { buildInputs: ["shared"] };
    await writeFile(manifestPath, JSON.stringify(manifest));
    const plugin = join(author, "src", "plugins.ts");
    const original = await readFile(plugin, "utf8");
    await writeFile(
      plugin,
      'import { transpose } from "../shared/axes";\n' +
        original.replace(
          "return { width, height };",
          "return transpose ? { width: height, height: width } : { width, height };",
        ),
    );
    const host = spawn(
      binary,
      ["-realm", "realm.mjs", "-state", join(shared, "state")],
      { cwd: author, stdio: ["pipe", "pipe", "pipe"] },
    );
    const exited = once(host, "exit");
    let diagnostics = "";
    host.stderr.setEncoding("utf8").on("data", (chunk) => {
      diagnostics += chunk;
    });
    const events = [];
    const input = createInterface({ input: host.stdout });
    input.on("line", (line) => events.push(JSON.parse(line)));
    const next = (after, match) =>
      until(
        () => events.slice(after).find(match),
        () => diagnostics,
      );
    const callable = (after = 0) =>
      next(
        after,
        ({ operation }) =>
          operation?.complete && operation.phase === "callable",
      );
    try {
      const first = await callable();
      assert.deepEqual(first.operation.result, { width: 3, height: 2 });

      let after = events.length;
      host.stdin.write("reload\n");
      const same = await next(
        after,
        ({ operation }) =>
          operation?.complete && operation.phase === "unchanged",
      );
      assert.equal(
        same.operation.observedInputs,
        first.operation.observedInputs,
      );

      after = events.length;
      host.stdin.write("query\n");
      const query = await next(after, ({ kind }) => kind === "query");
      assert.deepEqual(query.result, first.operation.result);

      const save = join(work, "inspector-save");
      after = events.length;
      await writeFile(save, axisSetting(true));
      await rename(save, axes);
      const replacement = await callable(after);
      assert.notEqual(
        replacement.operation.observedInputs,
        first.operation.observedInputs,
      );
      assert.notEqual(replacement.operation.release, first.operation.release);
      assert.equal(replacement.operation.originalInstances.length, 1);
      assert.deepEqual(replacement.operation.result, { width: 2, height: 3 });

      after = events.length;
      await rm(axes);
      await next(
        after,
        ({ operation }) =>
          operation?.complete && operation.phase === "build_failed",
      );
      after = events.length;
      host.stdin.write("query\n");
      const preserved = await next(after, ({ kind }) => kind === "query");
      assert.deepEqual(preserved.result, replacement.operation.result);
      after = events.length;
      await writeFile(save, axisSetting(true));
      await rename(save, axes);
      await next(
        after,
        ({ operation }) =>
          operation?.complete && operation.phase === "unchanged",
      );

      after = events.length;
      const image = join(author, "src", "assets", "sample.png");
      await writeFile(save, "broken image");
      await rename(save, image);
      await next(
        after,
        ({ operation }) =>
          operation?.complete && operation.phase === "unchanged",
      );
      after = events.length;
      host.stdin.write("query\n");
      const invalid = await next(after, ({ kind }) => kind === "error");
      assert.match(invalid.error, /image has no PNG header/);
      host.stdin.write("quit\n");
      const [code] = await exited;
      assert.equal(code, 0, diagnostics);
      assert.equal(events.at(-1).kind, "closed");
    } finally {
      if (host.exitCode === null) {
        host.kill("SIGKILL");
        await exited;
      }
      input.close();
    }
  },
);

async function until(predicate, diagnostics) {
  const deadline = Date.now() + 30000;
  for (;;) {
    const result = predicate();
    if (result) return result;
    if (Date.now() >= deadline)
      throw new Error("development workflow did not finish: " + diagnostics());
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
}
