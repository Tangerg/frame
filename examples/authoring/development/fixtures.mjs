import { execFile } from "node:child_process";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

export const root = fileURLToPath(new URL("../../../", import.meta.url));
export const execute = promisify(execFile);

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
    { cwd: join(root, "sdk") },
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
