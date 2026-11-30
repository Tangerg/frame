import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import {
  cp,
  mkdtemp,
  readFile,
  rm,
  symlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { createServer } from "node:http";
import { basename, join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import test from "node:test";

const root = fileURLToPath(new URL("../../../", import.meta.url));
const directory = fileURLToPath(new URL(".", import.meta.url));

test(
  "file changes complete the real controlled author development loop",
  { timeout: 120000 },
  async (t) => {
    const work = await mkdtemp(join(tmpdir(), "frame-development-workflow-"));
    t.after(() => rm(work, { recursive: true, force: true }));
    let dependencyAvailable = false;
    let holdPreview = false;
    const blockedPreviews = [];
    const dependency = createServer((request, response) => {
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
    const binary = process.env.FRAME_DEV_BINARY ?? join(work, "framedev");
    if (!process.env.FRAME_DEV_BINARY) {
      const build = spawn("go", ["build", "-o", binary, "./cmd/framedev"], {
        cwd: root,
        env: { ...process.env, GOWORK: "off" },
        stdio: ["ignore", "inherit", "inherit"],
      });
      const [code] = await once(build, "exit");
      assert.equal(code, 0, "build the actual development Host");
    }
    const author = join(work, "author");
    await cp(join(root, "examples", "authoring", "browser"), author, {
      recursive: true,
      filter: (path) => !["dist", "node_modules"].includes(basename(path)),
    });
    await symlink(
      join(root, "node_modules"),
      join(work, "node_modules"),
      "dir",
    );
    const sourcePath = join(author, "src", "plugins.ts");
    const original = await readFile(sourcePath, "utf8");
    const host = spawn(
      binary,
      [
        "-author",
        author,
        "-realm",
        join(directory, "realm.mjs"),
        "-state",
        join(work, "state"),
      ],
      { stdio: ["pipe", "pipe", "pipe"] },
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
                event.operation?.phase === phase && event.operation.complete,
            ),
        () => diagnostics,
      );
    const command = (text) => host.stdin.write(text + "\n");
    let completed = false;
    try {
      const first = await terminal("callable");
      assert.equal(first.operation.preview.document.title, "Public author");

      let after = events.length;
      command("reload");
      const same = await terminal("unchanged", after);
      assert.equal(same.operation.release, first.operation.release);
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
      const clientPath = join(author, "src", "client.ts");
      const client = await readFile(clientPath, "utf8");
      const adjusted = client.replace(
        "the author exercise declares only same-Realm native imports",
        "the author example handles only same-Realm native imports",
      );
      assert.notEqual(adjusted, client);
      await writeFile(clientPath, adjusted);
      const clientReload = await terminal("callable", after);
      assert.equal(clientReload.operation.release, first.operation.release);
      assert.equal(clientReload.operation.originalInstances, undefined);
      assert.ok(clientReload.operation.originalRealm);
      assert.equal(
        clientReload.operation.preview.document.title,
        "Public author",
      );

      after = events.length;
      await writeFile(sourcePath, original + "\nconst invalid syntax = ;\n");
      await terminal("build_failed", after);
      command("query");
      const preserved = await until(
        () => events.slice(after).find((event) => event.kind === "query"),
        () => diagnostics,
      );
      assert.equal(preserved.preview.document.title, "Public author");

      after = events.length;
      const updated = original.replace(
        "title,\n        html:",
        'title: "Reloaded " + title,\n        html:',
      );
      assert.notEqual(updated, original);
      await writeFile(sourcePath, updated);
      const second = await terminal("callable", after);
      assert.equal(
        second.operation.preview.document.title,
        "Reloaded Public author",
      );
      assert.notEqual(second.operation.release, first.operation.release);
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

      after = events.length;
      const brokenPreparation = updated.replace(
        "setup(context) {\n    const read = context.imports.files;",
        `async setup(context) {\n    if (!(await fetch(${JSON.stringify(dependencyURL)})).ok) throw new Error("development setup dependency unavailable");\n    const read = context.imports.files;`,
      );
      assert.notEqual(brokenPreparation, updated);
      await writeFile(sourcePath, brokenPreparation);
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
        sameCandidate.operation.preview.document.title,
        "Reloaded Public author",
      );
      assert.equal(
        events
          .slice(after)
          .some((event) => event.operation?.phase === "unchanged"),
        false,
      );

      after = events.length;
      await writeFile(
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
        recovered.operation.preview.document.title,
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
              event.error?.includes("preview already in progress"),
            ),
        () => diagnostics,
      );
      command("quit");
      const [code] = await exited;
      assert.equal(code, 0, diagnostics);
      await previewExited;
      assert.equal(blockedPreviews.length, 1);
      assert.equal(events.at(-1).kind, "closed");
      completed = true;
    } finally {
      for (const response of blockedPreviews) response.end();
      if (!completed && host.exitCode === null) {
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
