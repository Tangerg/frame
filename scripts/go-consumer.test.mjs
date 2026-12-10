import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

test("a failed verification leaves the candidate proxy unpublished", { skip: process.platform === "win32" }, (t) => {
  const work = mkdtempSync(join(tmpdir(), "frame-go-consumer-test-"));
  t.after(() => rmSync(work, { recursive: true, force: true }));
  const bin = join(work, "bin");
  mkdirSync(bin);
  // This go reports its executable suffix and refuses every install.
  writeFileSync(join(bin, "go"), '#!/bin/sh\nif [ "$1" = env ]; then echo; exit 0; fi\nexit 1\n');
  chmodSync(join(bin, "go"), 0o755);
  const destination = join(work, "verified-proxy");

  const result = spawnSync(
    process.execPath,
    [fileURLToPath(new URL("./go-consumer.mjs", import.meta.url)), "--proxy", destination, "--managed-go"],
    { env: { ...process.env, PATH: bin + delimiter + process.env.PATH }, encoding: "utf8" },
  );

  assert.notEqual(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stderr, /go install/);
  assert.equal(existsSync(destination), false);
});
