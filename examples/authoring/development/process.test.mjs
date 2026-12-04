import assert from "node:assert/strict";
import { cp, readFile, readdir, rename, writeFile } from "node:fs/promises";
import { join } from "node:path";
import test from "node:test";
import {
  developmentBinary,
  developmentWorkspace,
  execute,
  sdkArchive,
  until,
} from "./fixtures.mjs";

test("a finished workflow reaps its waiting CLI and removes its state", async (t) => {
  let fixture, child;
  try {
    await t.test("leave the CLI waiting for input", async (owner) => {
      fixture = await developmentWorkspace(owner, "frame-dev-exit-", "SIGTERM");
      child = await fixture.start(process.execPath, [
        "-e",
        "process.stdin.resume()",
      ]);
    });
    assert.ok(child.host.exitCode !== null || child.host.signalCode !== null);
    await assert.rejects(readdir(fixture.work), { code: "ENOENT" });
    await assert.rejects(fixture.start(process.execPath, ["--version"]));
  } finally {
    if (child && child.host.exitCode === null && child.host.signalCode === null)
      child.host.kill("SIGKILL");
  }
});

const python = process.env.FRAME_PYTHON_EXECUTABLE;

if (python) {
  test("installed Python plugin process reloads", { timeout: 90000 }, (t) =>
    reloadProcess(t, "python", "worker.py", python),
  );
} else {
  test("packed Node plugin process reloads", { timeout: 90000 }, (t) =>
    reloadProcess(t, "node", "worker.mjs", process.execPath),
  );
}

async function reloadProcess(t, runtime, entry, interpreter) {
  const { work, start } = await developmentWorkspace(
    t,
    "frame-dev-process-",
    "SIGTERM",
  );
  const author = join(work, "author");
  await cp(new URL("./process/", import.meta.url), author, { recursive: true });
  if (runtime === "node") {
    const archive = await sdkArchive(work);
    await execute("npm", ["install", "--no-audit", "--no-fund", archive], {
      cwd: author,
    });
  }
  const binary = await developmentBinary(work);
  const source = join(author, entry);
  const original = await readFile(source, "utf8");
  const save = async (text) => {
    const staged = join(work, "save");
    await writeFile(staged, text);
    await rename(staged, source);
  };
  const { host, exited, events, diagnostics } = await start(binary, [
    "process",
    "-author",
    author,
    "-runtime",
    runtime,
    "-interpreter",
    interpreter,
    "-entry",
    entry,
    "-contract",
    "service.json",
    "-query",
    "greet",
    "-input",
    '"Frame"',
  ]);
  const waitFor = (predicate, after = 0) =>
    until(
      () => events.slice(after).find(predicate),
      () => diagnostics() + JSON.stringify(events.slice(-4)),
    );
  const terminal = async (phase, after = 0) =>
    (
      await waitFor(
        ({ operation, kind }) =>
          kind === "operation" &&
          operation?.complete &&
          operation.phase === phase,
        after,
      )
    ).operation;
  const command = async (name, kind = name) => {
    const after = events.length;
    host.stdin.write(`${name}\n`);
    return await waitFor((event) => event.kind === kind, after);
  };
  const first = await terminal("callable");
  assert.equal(first.result.greeting, "Hello, Frame");
  let after = events.length;
  await save("= invalid syntax\n");
  await terminal("build_failed", after);
  const preserved = await command("query");
  assert.deepEqual(preserved.result, first.result);

  after = events.length;
  await save(original.replace("Hello,", "Welcome,"));
  const second = await terminal("callable", after);
  assert.equal(second.result.greeting, "Welcome, Frame");
  assert.notEqual(second.result.pid, first.result.pid);
  assert.notEqual(second.release, first.release);
  assert.equal(second.originalInstances.length, 1);
  const status = await command("status");
  assert.equal(status.operation.id, second.id);
  const old = status.diagnostics.executions.find(
    ({ id }) => id === second.originalInstances[0],
  );
  assert.equal(old.state, "released");
  assert.ok(old.exit.id);
  assert.ok(
    events
      .slice(after)
      .some(
        ({ operation }) =>
          operation?.id === second.id && operation.phase === "retiring",
      ),
  );

  after = events.length;
  host.stdin.write("reload\n");
  const unchanged = await terminal("unchanged", after);
  assert.equal(unchanged.release, second.release);
  assert.deepEqual(unchanged.result, second.result);
  assert.equal(unchanged.originalInstances, undefined);
  const closed = await command("quit", "closed");
  assert.equal(closed.error, undefined);
  assert.deepEqual(await exited, [0, null], diagnostics());
  assert.equal(
    (await readdir(author)).some((name) => name.startsWith(".frame-process-")),
    false,
  );
}
