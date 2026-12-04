import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("downloaded SDK cannot borrow a different dependency contract from the checkout", async () => {
  const root = fileURLToPath(new URL("../", import.meta.url));
  const directory = await mkdtemp(join(tmpdir(), "frame-altered-artifact-"));
  try {
    const packagePath = join(directory, "package");
    await mkdir(packagePath);
    await cp(join(root, "sdk/typescript/dist"), join(packagePath, "dist"), {
      recursive: true,
    });
    const manifest = JSON.parse(
      await readFile(join(root, "sdk/typescript/package.json"), "utf8"),
    );
    manifest.dependencies["frame-undeclared-release-dependency"] = "1.0.0";
    await writeFile(
      join(packagePath, "package.json"),
      JSON.stringify(manifest),
    );
    const archive = join(directory, "altered.tgz");
    execFileSync("tar", ["-czf", archive, "-C", directory, "package"]);
    const checked = spawnSync(
      process.execPath,
      [join(root, "scripts/check-pack.mjs"), "--artifact", archive],
      {
        cwd: directory,
        encoding: "utf8",
        timeout: 10_000,
      },
    );
    assert.equal(checked.error, undefined);
    assert.equal(checked.status, 1);
    assert.match(
      checked.stderr,
      /archive release manifest differs: dependencies/,
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
