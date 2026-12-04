import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { createInterface } from "node:readline";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

export const root = fileURLToPath(new URL("../../../", import.meta.url));
export const execute = promisify(execFile);

// A test timeout can leave the body suspended in an await. Teardown joins the
// original CLI before its state directory is removed, even in that case.
export async function developmentWorkspace(t, prefix, stopSignal) {
  const directory = mkdtemp(join(tmpdir(), prefix));
  let host, exited;
  t.after(async () => {
    try {
      if (host && host.exitCode === null && host.signalCode === null)
        host.kill(stopSignal);
      await exited;
    } finally {
      await rm(await directory, { recursive: true, force: true });
    }
  });
  const work = await directory;
  async function start(binary, args, cwd = work) {
    t.signal.throwIfAborted();
    if (host) throw new Error("development workspace already owns a host");
    host = spawn(binary, args, { cwd, stdio: "pipe" });
    exited = new Promise((resolve) => {
      host.once("close", (code, signal) => resolve([code, signal]));
    });
    const events = [];
    let stderr = "";
    host.stderr.setEncoding("utf8").on("data", (chunk) => {
      stderr += chunk;
    });
    createInterface({ input: host.stdout }).on("line", (line) =>
      events.push(JSON.parse(line)),
    );
    await once(host, "spawn");
    return { host, exited, events, diagnostics: () => stderr };
  }
  return { work, start };
}

export async function developmentBinary(work) {
  if (process.env.FRAME_DEV_BINARY) return process.env.FRAME_DEV_BINARY;
  const binary = join(work, "framedev");
  await execute("go", ["build", "-o", binary, "./cmd/framedev"], {
    cwd: root,
    env: { ...process.env, GOWORK: "off" },
  });
  return binary;
}

export async function sdkArchive(work) {
  if (process.env.FRAME_DEV_SDK_ARCHIVE)
    return resolve(process.env.FRAME_DEV_SDK_ARCHIVE);
  const { stdout } = await execute(
    "npm",
    ["pack", "--json", "--ignore-scripts", "--pack-destination", work],
    { cwd: join(root, "sdk/typescript") },
  );
  const [packed] = JSON.parse(stdout);
  return join(work, packed.filename);
}

export async function until(predicate, diagnostics) {
  const deadline = Date.now() + 30000;
  for (;;) {
    const result = predicate();
    if (result) return result;
    if (Date.now() >= deadline)
      throw new Error("development workflow did not finish: " + diagnostics());
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
}
