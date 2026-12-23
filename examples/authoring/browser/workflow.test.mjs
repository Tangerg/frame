import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout } from "node:timers/promises";
import { fileURLToPath, pathToFileURL } from "node:url";
import test from "node:test";

const directory = fileURLToPath(new URL(".", import.meta.url));

// This author exercise executes native JavaScript in Node, the real Go Host,
// SQLite and HTTP. The separate document workflow tests an actual browser engine.
test("public TS author tasks use the real Host and original resource owners", { timeout: 30000 }, async (t) => {
  const binary = process.env.FRAME_AUTHOR_HOST_BINARY;
  assert.ok(binary, "build authorhost and set FRAME_AUTHOR_HOST_BINARY");
  const state = await mkdtemp(join(tmpdir(), "frame-public-author-"));
  const server = spawn(binary, ["-state", state, "-package", join(directory, "dist")], {
    stdio: ["ignore", "pipe", "pipe"],
  });
  const exited = once(server, "exit");
  let diagnostics = "";
  let output = "";
  server.stderr.setEncoding("utf8").on("data", (chunk) => {
    diagnostics += chunk;
  });
  server.stdout.setEncoding("utf8").on("data", (chunk) => {
    output += chunk;
  });
  let client;
  let completed = false;
  try {
    await until(
      () => output.includes("\n"),
      () => diagnostics,
    );
    const bootstrap = JSON.parse(output.slice(0, output.indexOf("\n")));
    const { connect, converters, sha256, validators } = await import(
      pathToFileURL(join(directory, "dist/client.mjs")).href
    );
    let releasedURL;
    const lostAcquisitionReply = (error) =>
      error.code === "outcome_unknown" && error.cause?.message === "lost acquisition reply";
    let observeControl;
    const originalFetch = globalThis.fetch;
    t.mock.method(globalThis, "fetch", async (input, init) => {
      const response = await originalFetch(input, init);
      if (observeControl && new URL(input).pathname === "/frame/control" && init.body)
        await observeControl(JSON.parse(init.body), response);
      return response;
    });
    client = connect(bootstrap, (error) => {
      if (error?.name === "PartialSetupFailure") releasedURL = error.releasedURL;
    });
    const converter = await client.activate("converter");
    assert.deepEqual(await client.activate("converter"), converter);
    const reference = {
      path: "hello.md",
      revision: await sha256(await readFile(join(directory, "src/assets/hello.md"))),
    };

    await t.test("a task that selected nothing can be run again", async () => {
      const task = client.createConversion(converter, reference);
      await assert.rejects(task.run(), /requires both Points/);
      await client.activate("validator");
      const rendered = await task.run();
      await rendered.with((resource) => assert.equal(resource.document.title, "Public author"));
      await task.close();
      await assert.rejects(task.run(), { code: "closed" });
    });

    await t.test("a task runs again once the Host has ended the Use of a lost reply", async () => {
      const acquired = [];
      const withdrawn = [];
      observeControl = async ({ method, input }, response) => {
        if (method === "withdraw" && response.ok) withdrawn.push(input);
        if (method !== "acquire") return;
        assert.ok(response.ok);
        await response.clone().arrayBuffer();
        acquired.push(input.command);
        if (acquired.length === 1) throw new Error("lost acquisition reply");
      };
      const task = client.createConversion(converter, reference);
      try {
        assert.equal(acquired.length, 0);
        await assert.rejects(task.run(), lostAcquisitionReply);
        await until(
          () => withdrawn.length > 0,
          () => diagnostics,
        );
        assert.deepEqual(withdrawn, acquired);
        const [rendered, concurrent] = await Promise.all([task.run(), task.run()]);
        assert.equal(rendered, concurrent);
        await rendered.with((resource) => assert.equal(resource.document.title, "Public author"));
        assert.equal(acquired.length, 2);
      } finally {
        observeControl = undefined;
        await task.close();
      }
    });

    await t.test("closing a task while it acquires its Use releases that without running the conversion", async () => {
      const before = await client.activity();
      const answered = Promise.withResolvers();
      const delivered = Promise.withResolvers();
      observeControl = async ({ method }) => {
        if (method !== "acquire") return;
        answered.resolve();
        await delivered.promise;
      };
      const task = client.createConversion(converter, { ...reference, path: "wait.md" });
      try {
        const refused = assert.rejects(task.run(), { code: "closed" });
        await answered.promise;
        const closing = task.close();
        delivered.resolve();
        await refused;
        await closing;
        assert.deepEqual(client.session.pendingProofs, []);
        assert.deepEqual(await client.activity(), before);
      } finally {
        observeControl = undefined;
        delivered.resolve();
        await task.close();
      }
    });

    await t.test("FileReader import and a single multi-Point Use return a resource", async () => {
      const input = { ...reference };
      const task = client.createConversion(converter, input);
      input.path = "untitled.md";
      const rendered = await task.run();
      let url;
      await rendered.with(async (resource) => {
        assert.equal(resource.document.title, "Public author");
        assert.deepEqual(resource.source, reference);
        assert.deepEqual(resource.diagnostics, []);
        url = resource.url;
        assert.match(await (await fetch(url)).text(), /<h1>Public author<\/h1>/);
        assert.equal(Reflect.set(resource, "url", "blob:reassigned"), false);
      });
      assert.equal((await rendered.close()).status, "released");
      await assert.rejects(fetch(url));
      await assert.rejects(async () => rendered.with(() => {}), { code: "closed" });
      await until(
        () => client.session.pendingProofs.length === 0,
        () => diagnostics,
      );
      const untitled = client.createConversion(converter, {
        path: "untitled.md",
        revision: await sha256(new TextEncoder().encode("A document without a title.\n")),
      });
      const validation = await untitled.run();
      await validation.with((resource) => {
        assert.equal(resource.document.title, "");
        assert.deepEqual(resource.diagnostics, [{ rule: "title", message: "A document title is required." }]);
      });
      assert.equal((await validation.close()).status, "released");
      await until(
        () => client.session.pendingProofs.length === 0,
        () => diagnostics,
      );
      assert.deepEqual(client.failures, []);
    });

    await t.test("closing the original Use aborts and joins the active FileReader", async () => {
      const task = client.createConversion(converter, { ...reference, path: "wait.md" });
      const result = task.run();
      let settled = false;
      void result.then(
        () => {
          settled = true;
        },
        () => {
          settled = true;
        },
      );
      const failed = assert.rejects(result);
      await until(
        async () => (await client.activity()).started === 1,
        () => diagnostics,
      );
      assert.equal(settled, false, "the source must still be pending when cancellation enters its original Use");
      await task.close();
      await failed;
      assert.equal(settled, true, "Use release must join the cancelled converter");
      await until(
        async () => (await client.activity()).cancelled === 1,
        () => diagnostics,
      );
      await until(
        () => client.session.pendingProofs.length === 0,
        () => diagnostics,
      );
    });

    await t.test("a failed setup releases its resource and leaves the other Units serving", async () => {
      await assert.rejects(client.activate("partial"));
      const failure = client.failures.find((error) => error?.name === "PartialSetupFailure");
      assert.ok(failure, client.failures.map(String).join("\n"));
      assert.equal(typeof releasedURL, "string");
      await assert.rejects(fetch(releasedURL));
      const snapshot = await client.session.snapshot([converters.ref, validators.ref]);
      assert.deepEqual(snapshot.candidates.map(({ source }) => source.unitId).sort(), ["converter", "validator"]);
      await until(
        () => client.session.pendingProofs.length === 0,
        () => diagnostics,
      );
      assert.deepEqual(
        client.failures.map((error) => error.name),
        ["PartialSetupFailure"],
        client.failures.map((error) => `${error.code ?? error.name}: ${error.message}`).join("\n"),
      );
    });

    await t.test("closing the client releases a task that is still open", async () => {
      const rendered = await client.createConversion(converter, reference).run();
      const url = await rendered.with((resource) => resource.url);
      await client.close();
      assert.deepEqual(client.session.pendingProofs, []);
      await assert.rejects(async () => rendered.with(() => {}), { code: "closed" });
      await assert.rejects(fetch(url));
    });
    client = undefined;
    completed = true;
  } finally {
    if (client)
      await client.close().catch((error) => {
        diagnostics += String(error);
      });
    if (server.exitCode === null) server.kill(completed ? "SIGINT" : "SIGKILL");
    const [code] = await exited;
    await rm(state, { recursive: true, force: true });
    if (completed) assert.equal(code, 0, diagnostics);
  }
});

async function until(predicate, diagnostic) {
  const deadline = Date.now() + 10000;
  while (!(await predicate())) {
    if (Date.now() >= deadline) throw new Error("author workflow did not finish: " + diagnostic());
    await setTimeout(10);
  }
}
