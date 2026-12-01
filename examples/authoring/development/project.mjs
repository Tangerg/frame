import { copyFile, cp, mkdir, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import sdk from "../../../sdk/package.json" with { type: "json" };

const tools = fileURLToPath(new URL("../browser/", import.meta.url));
const realm = fileURLToPath(new URL(".", import.meta.url));
const toolchain = new URL("../../../package.json", import.meta.url);

export async function writeProject(source, destination) {
  await mkdir(destination);
  const src = join(destination, "src");
  const input = resolve(source);
  await cp(input, src, {
    recursive: true,
    filter: (path) => path !== join(input, "author"),
  });
  await cp(join(tools, "src", "author"), join(src, "author"), {
    recursive: true,
  });
  for (const file of ["build.mjs", "tsconfig.json"])
    await copyFile(join(tools, file), join(destination, file));
  for (const file of ["realm.mjs", "chromium.mjs", "contracts.generated.ts"])
    await copyFile(join(realm, file), join(destination, file));

  const { type, scripts } = JSON.parse(
    await readFile(join(tools, "package.json"), "utf8"),
  );
  const { devDependencies } = JSON.parse(await readFile(toolchain, "utf8"));
  await writeFile(
    join(destination, "package.json"),
    JSON.stringify(
      {
        private: true,
        type,
        scripts: { build: scripts.build },
        dependencies: { [sdk.name]: sdk.version },
        devDependencies: {
          playwright: devDependencies.playwright,
          typescript: devDependencies.typescript,
          vite: devDependencies.vite,
        },
      },
      null,
      2,
    ) + "\n",
  );
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
) {
  const [source, destination] = process.argv.slice(2);
  if (!source || !destination || process.argv.length !== 4)
    throw new Error("usage: node project.mjs <author-src> <new-project>");
  await writeProject(source, destination);
}
