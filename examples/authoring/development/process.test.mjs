import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import {
  cp,
  mkdtemp,
  readFile,
  readdir,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import test from "node:test";
import { developmentBinary, execute, sdkArchive, until } from "./fixtures.mjs";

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
  const work = await mkdtemp(join(tmpdir(), "frame-dev-process-"));
  t.after(() => rm(work, { recursive: true, force: true }));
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
  const host = spawn(
    binary,
    [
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
    ],
    { cwd: work, stdio: ["pipe", "pipe", "pipe"] },
  );
  const exited = once(host, "exit");
  let diagnostics = "";
  host.stderr.setEncoding("utf8").on("data", (chunk) => {
    diagnostics += chunk;
  });
  const events = [];
  const output = createInterface({ input: host.stdout });
  output.on("line", (line) => events.push(JSON.parse(line)));
  const waitFor = (predicate, after = 0) =>
    until(
      () => events.slice(after).find(predicate),
      () => diagnostics + JSON.stringify(events.slice(-4)),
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
  try {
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
    assert.deepEqual(await exited, [0, null], diagnostics);
    assert.equal(
      (await readdir(author)).some((name) =>
        name.startsWith(".frame-process-"),
      ),
      false,
    );
  } finally {
    if (host.exitCode === null && host.signalCode === null) {
      host.kill();
      await exited;
    }
    output.close();
  }
}
