// Consume the published SDK tarball and public Go module.
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const { values: args } = parseArgs({ options: { tag: { type: "string" } } });
const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const usage = (message) => {
  console.error(`check-published: ${message}`);
  process.exit(2);
};
const git = (...argv) => execFileSync("git", argv, { cwd: root, encoding: "utf8" }).trim();

if (!args.tag || !/^v0\.\d+\.\d+$/.test(args.tag)) usage("expected --tag with a v0 release tag");
const clean = spawnSync("git", ["diff", "--quiet", "HEAD", "--"], { cwd: root }).status === 0;
if (git("rev-parse", "HEAD") !== git("rev-parse", `refs/tags/${args.tag}^{commit}`) || !clean)
  usage("published consumption requires the unmodified release tag's tracked sources");
const { version } = JSON.parse(readFileSync(join(root, "sdk/typescript/package.json"), "utf8"));
if (args.tag !== "v" + version) usage("release tag must match the checked-out SDK manifest");
const module = /^module github\.com\/(\S+)$/m.exec(readFileSync(join(root, "go.mod"), "utf8"));
if (!module) throw new Error("expected the published GitHub Go module");

async function download(url, limit) {
  const response = await fetch(url, {
    headers: { "User-Agent": "frame-release-consumer" },
    signal: AbortSignal.timeout(60_000),
  });
  if (!response.ok) throw new Error(`release request failed with ${response.status}: ${url}`);
  const data = new Uint8Array(await response.arrayBuffer());
  if (data.byteLength > limit) throw new Error(`release response exceeds ${limit} bytes: ${url}`);
  return data;
}

function assetURL(release, name) {
  const urls = release.assets.filter((asset) => asset.name === name).map((asset) => asset.browser_download_url);
  if (urls.length !== 1) throw new Error(`expected exactly one published asset named ${name}`);
  return urls[0];
}

const release = JSON.parse(
  new TextDecoder().decode(
    await download(`https://api.github.com/repos/${module[1]}/releases/tags/${args.tag}`, 1 << 20),
  ),
);
if (release.draft || release.tag_name !== args.tag) throw new Error("expected the exact published release");
const checksums = new TextDecoder().decode(await download(assetURL(release, "SHA256SUMS"), 1 << 20)).split("\n");
const name = `frame-sdk-${version}.tgz`;
const digests = checksums.flatMap((line) => {
  const match = /^([0-9a-f]{64}) [ *](.+)$/.exec(line);
  return match && match[2] === name ? [match[1]] : [];
});
if (digests.length !== 1) throw new Error(`expected exactly one published checksum for ${name}`);
const archive = await download(assetURL(release, name), 64 << 20);
if (createHash("sha256").update(archive).digest("hex") !== digests[0])
  throw new Error(`downloaded ${name} differs from its published checksum`);

const directory = mkdtempSync(join(tmpdir(), "frame-published-consumer-"));
try {
  const path = join(directory, name);
  writeFileSync(path, archive);
  execFileSync("npm", ["run", "check:pack", "--", "--artifact", path], { cwd: root, stdio: "inherit" });
  execFileSync(
    process.execPath,
    ["scripts/go-consumer.mjs", "--public", "--version", args.tag, "--development", "--published-sdk", path],
    { cwd: root, stdio: "inherit" },
  );
} finally {
  rmSync(directory, { recursive: true, force: true });
}
console.log(`Verified downloaded ${name} and public Go module ${args.tag}.`);
