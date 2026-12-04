import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { chmod, readdir, rm } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";

export function documentHost(state, documents, web) {
  let child, exited;
  let diagnostics = "";
  return {
    get diagnostics() {
      return diagnostics;
    },
    async start(address = "127.0.0.1:0", publications) {
      const binary = process.env.FRAME_DOCUMENT_BINARY;
      assert.ok(
        binary,
        "build the document command and set FRAME_DOCUMENT_BINARY",
      );
      child = spawn(
        binary,
        [
          "-command",
          "serve",
          "-state",
          state,
          "-documents",
          documents,
          "-listen",
          address,
          ...(web ? ["-web", web] : []),
          ...(publications ? ["-publications", publications] : []),
        ],
        { stdio: ["ignore", "ignore", "pipe"] },
      );
      const listening = Promise.withResolvers();
      child.once("error", listening.reject);
      exited = new Promise((resolve) =>
        child.once("close", (code, signal) => resolve([code, signal])),
      );
      createInterface({ input: child.stderr }).on("line", (line) => {
        diagnostics += line + "\n";
        const match = /listening at (http:\/\/[^;]+);/.exec(line);
        if (match) listening.resolve(match[1]);
      });
      const deadline = setTimeout(
        () =>
          listening.reject(
            new Error("document host did not listen: " + diagnostics),
          ),
        15_000,
      );
      try {
        return await Promise.race([
          listening.promise,
          exited.then(([code, signal]) => {
            throw new Error(
              "document host exited before listening (" +
                (signal ?? code) +
                "): " +
                diagnostics,
            );
          }),
        ]);
      } finally {
        clearTimeout(deadline);
      }
    },
    stop(signal) {
      if (child?.exitCode === null && child.signalCode === null)
        child.kill(signal);
      return exited;
    },
  };
}

export async function removeDocumentState(state) {
  async function writable(path) {
    await chmod(path, 0o700);
    for (const entry of await readdir(path, { withFileTypes: true }))
      if (entry.isDirectory()) await writable(join(path, entry.name));
  }
  await writable(state);
  await rm(state, { recursive: true, force: true });
}
