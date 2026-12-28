import { taskView } from "./task-fixture.mjs";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { setImmediate } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { Window } from "happy-dom";
import { build } from "vite";

const root = fileURLToPath(new URL(".", import.meta.url));
const ACTION_TIMEOUT_MILLISECONDS = 5_000;

async function withApplication(t, intercept, inspect) {
  const bundle = await build({ root, logLevel: "silent", build: { write: false } });
  const entry = bundle.output.find((output) => output.type === "chunk" && output.isEntry);
  assert.ok(entry);
  const window = new Window({
    url: "http://127.0.0.1:8088",
    settings: { disableCSSFileLoading: true, disableJavaScriptFileLoading: true, disableIframePageLoading: true },
  });
  window.document.write(await readFile(new URL("index.html", import.meta.url), "utf8"));
  const originals = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    MutationObserver: globalThis.MutationObserver,
    fetch: globalThis.fetch,
  };
  Object.assign(globalThis, {
    window,
    document: window.document,
    HTMLElement: window.HTMLElement,
    MutationObserver: window.MutationObserver,
  });
  const realm = "realm";
  const credentials = { realm, token: "test-token", resumeToken: "test-resume", maxMessageBytes: 1_048_576 };
  const requests = [];
  const element = (id) => window.document.getElementById(id);
  function selectTask(id) {
    const input = element("task");
    input.value = id;
    input.dispatchEvent(new window.Event("input"));
  }
  async function click(id) {
    element(id).click();
    const deadline = Date.now() + ACTION_TIMEOUT_MILLISECONDS;
    while (element(id).disabled) {
      if (Date.now() > deadline) throw new Error(`action did not settle: ${id}`);
      await setImmediate();
    }
  }
  globalThis.fetch = async (input, init) => {
    const url = new URL(input, window.location.href);
    const path = url.pathname;
    const body = init?.body ? JSON.parse(init.body) : undefined;
    requests.push({ path, body });
    return intercept({ path, url, body, signal: init?.signal }, async () => {
      switch (path) {
        case "/api/realm/open":
        case "/api/realm/resume":
          return Response.json(credentials);
        case "/api/contracts":
          return Response.json({
            previews: {
              name: "documents.preview",
              version: "1",
              digest: "a".repeat(64),
              kind: "point",
              mode: "native",
            },
          });
        case "/api/preview/activate":
          throw new TypeError("activation transport unavailable");
        case "/api/realm/seal":
        case "/api/recover":
          return Response.json(null);
        case "/api/queue":
          return Response.json(taskView(body.id, "queued"));
        case "/api/run":
          return Response.json(taskView("original-task"));
        case "/frame/control":
          if (body.method === "poll") {
            if (body.input.after !== undefined) {
              await new Promise((_resolve, reject) =>
                init.signal.addEventListener("abort", () => reject(init.signal.reason), { once: true }),
              );
            }
            return Response.json({ realm, revision: "0", sealed: false, plans: [], fences: [] });
          }
          throw new Error(`unexpected control method: ${body.method}`);
        default:
          throw new Error(`unexpected request: ${path}`);
      }
    });
  };
  let loaded = false;
  try {
    await import(
      "data:text/javascript;base64," + Buffer.from(entry.code).toString("base64") + "#" + encodeURIComponent(t.name)
    );
    loaded = true;
    await inspect({ click, element, requests, credentials, selectTask });
  } finally {
    try {
      if (loaded) await click("close");
    } finally {
      await window.happyDOM.abort();
      Object.assign(globalThis, originals);
    }
  }
}

async function until(predicate, message) {
  const deadline = Date.now() + ACTION_TIMEOUT_MILLISECONDS;
  while (!predicate()) {
    if (Date.now() > deadline) throw new Error(message);
    await setImmediate();
  }
}

function refusedApplicationCredential() {
  return Response.json(
    { code: "unauthenticated", error: "The application token is missing or wrong." },
    { status: 401 },
  );
}

test("connection recovery retries activation in the original Realm and exposes an unavailable preview", async (t) => {
  await withApplication(
    t,
    (_request, next) => next(),
    async ({ click, element, requests, credentials }) => {
      await click("connect");
      assert.match(element("error").textContent, /No valid answer from the server \(activatePreview\)/);
      await click("connect");
      assert.match(element("error").textContent, /No valid answer from the server \(activatePreview\)/);
      await click("reconnect");
      assert.match(element("error").textContent, /No valid answer from the server \(activatePreview\)/);
      assert.equal(requests.filter(({ path }) => path === "/api/realm/open").length, 1);
      const activations = requests.filter(({ path }) => path === "/api/preview/activate");
      assert.equal(activations.length, 3);
      for (const { body } of activations) {
        assert.deepEqual(body, { token: credentials.token });
      }
      element("task").value = "original-task";
      await click("convert");
      assert.match(element("status").textContent, /original-task: completed/);
      assert.match(element("error").textContent, /The preview is not ready\./);
      assert.equal(element("preview").querySelector("iframe"), null);
      await click("close");
      assert.match(element("connection-state").textContent, /^Preview released\./);
      assert.equal(element("reload").disabled, false);
    },
  );
});

test("release cancels pending activation before joining it and waits for actual completion", async (t) => {
  const activation = Promise.withResolvers();
  let activationSignal;
  await withApplication(
    t,
    async (request, next) => {
      if (request.path === "/api/preview/activate") {
        activationSignal = request.signal;
        await activation.promise;
        request.signal.throwIfAborted();
      }
      return next();
    },
    async ({ click, element, requests }) => {
      element("connect").click();
      await until(() => activationSignal !== undefined, "activation was not dispatched");
      element("close").click();
      try {
        await until(() => requests.some(({ path }) => path === "/api/realm/seal"), "release waited behind activation");
        assert.equal(activationSignal.aborted, true);
        assert.equal(element("close").disabled, true, "incomplete work cannot claim released");
        assert.equal(element("reload").disabled, true);
        element("reconnect").click();
        assert.equal(requests.filter(({ path }) => path === "/api/realm/resume").length, 0);
      } finally {
        activation.resolve();
      }
      await until(() => !element("close").disabled, "release did not join the original activation");
      assert.equal(element("error").textContent, "");
      assert.match(element("connection-state").textContent, /^Preview released\./);
      assert.equal(requests.filter(({ path }) => path === "/api/realm/open").length, 1);
      assert.equal(requests.filter(({ path }) => path === "/api/preview/activate").length, 1);
      assert.equal(element("connect").disabled, true);
      await click("close");
    },
  );
});

test("release resolves an uncertain opening with its original identity before sealing it", async (t) => {
  const opening = Promise.withResolvers();
  await withApplication(
    t,
    async (request, next) => {
      if (request.path === "/api/realm/open") await opening.promise;
      return next();
    },
    async ({ element, requests }) => {
      element("connect").click();
      await until(() => requests.some(({ path }) => path === "/api/realm/open"), "opening was not dispatched");
      element("close").click();
      try {
        await until(
          () => requests.filter(({ path }) => path === "/api/realm/open").length === 2,
          "cleanup did not resolve the original opening",
        );
        const opens = requests.filter(({ path }) => path === "/api/realm/open");
        assert.deepEqual(opens[1].body, opens[0].body);
        assert.equal(element("close").disabled, true);
        assert.equal(element("reload").disabled, true);
        assert.equal(requests.filter(({ path }) => path === "/api/realm/seal").length, 0);
      } finally {
        opening.resolve();
      }
      await until(() => !element("close").disabled, "original Realm did not settle");
      assert.equal(element("error").textContent, "");
      assert.equal(requests.filter(({ path }) => path === "/api/realm/seal").length, 1);
      assert.equal(requests.filter(({ path }) => path === "/api/contracts").length, 0);
      assert.equal(requests.filter(({ path }) => path === "/frame/control").length, 0);
      assert.equal(requests.filter(({ path }) => path === "/api/preview/activate").length, 0);
      assert.equal(element("connect").disabled, true);
      assert.equal(element("reload").disabled, false);
    },
  );
});

test("a credential refusal during retry retains the uncertain opening", async (t) => {
  let opens = 0;
  await withApplication(
    t,
    (request, next) => {
      if (request.path === "/api/realm/open") {
        opens++;
        if (opens === 1) throw new TypeError("opening reply lost");
        if (opens === 2) return refusedApplicationCredential();
      }
      return next();
    },
    async ({ click, element, requests }) => {
      await click("connect");
      assert.match(element("error").textContent, /No valid answer from the server \(openRealm\)/);
      await click("connect");
      assert.equal(element("error").textContent, "The application token is missing or wrong.");
      await click("close");
      assert.match(element("connection-state").textContent, /^Preview released\./);
      const openings = requests.filter(({ path }) => path === "/api/realm/open");
      assert.equal(openings.length, 3);
      assert.deepEqual(openings[1].body, openings[0].body);
      assert.deepEqual(openings[2].body, openings[0].body);
      assert.equal(requests.filter(({ path }) => path === "/api/realm/seal").length, 1);
    },
  );
});

test("contract discovery retry retains an acknowledged opening without opening another Realm", async (t) => {
  let discoveries = 0;
  await withApplication(
    t,
    (request, next) => {
      if (request.path === "/api/contracts" && ++discoveries === 1) throw new Error("contract discovery unavailable");
      return next();
    },
    async ({ click, element, requests }) => {
      await click("connect");
      assert.match(element("error").textContent, /No valid answer from the server \(contracts\)/);
      await click("connect");
      assert.match(element("error").textContent, /No valid answer from the server \(activatePreview\)/);
      assert.equal(requests.filter(({ path }) => path === "/api/realm/open").length, 1);
      assert.equal(discoveries, 2);
      assert.equal(requests.filter(({ path }) => path === "/api/realm/resume").length, 0);
      await click("close");
      assert.match(element("connection-state").textContent, /^Preview released\./);
    },
  );
});

test("document actions retain their original task when the selection changes", async (t) => {
  const queue = Promise.withResolvers();
  const cancel = Promise.withResolvers();
  const calls = [];
  await withApplication(
    t,
    async ({ path, url, body }, next) => {
      if (!["/api/queue", "/api/run", "/api/cancel", "/api/tasks"].includes(path)) return next();
      const id = body ? body.id : url.searchParams.get("id");
      calls.push({ path: path + url.search, id });
      if (path === "/api/queue") await queue.promise;
      if (path === "/api/cancel") await cancel.promise;
      return Response.json(path === "/api/cancel" ? null : taskView(id));
    },
    async ({ element, click, selectTask }) => {
      element("token").value = "action-test-credential";
      try {
        selectTask("convert-original");
        const converting = click("convert");
        await until(() => calls.length === 1, "original task was not queued");
        selectTask("convert-new-selection");
        queue.resolve();
        await converting;
        assert.deepEqual(calls, [
          { path: "/api/queue", id: "convert-original" },
          { path: "/api/run", id: "convert-original" },
        ]);
        assert.equal(element("status").textContent, "convert-new-selection: not loaded");

        selectTask("cancel-original");
        const cancelling = click("cancel");
        await until(() => calls.length === 3, "original cancellation was not submitted");
        selectTask("cancel-new-selection");
        cancel.resolve();
        await cancelling;
        assert.deepEqual(calls.slice(2), [
          { path: "/api/cancel", id: "cancel-original" },
          { path: "/api/tasks?id=cancel-original", id: "cancel-original" },
        ]);
        assert.equal(element("status").textContent, "cancel-new-selection: not loaded");
        assert.equal(element("error").textContent, "");
      } finally {
        queue.resolve();
        cancel.resolve();
      }
    },
  );
});

test("a failed run shows the task that the server stored", async (t) => {
  const task = { ...taskView("failing", "failed"), failure: "no heading" };
  await withApplication(
    t,
    (request, next) =>
      request.path === "/api/run"
        ? Response.json({ code: "internal", error: "run failed", task }, { status: 500 })
        : next(),
    async ({ click, element, selectTask }) => {
      selectTask("failing");
      await click("run");
      assert.equal(element("error").textContent, "run failed");
      assert.equal(element("forget-pages").hidden, true);
      assert.equal(element("status").textContent, "failing: failed — no heading");
    },
  );
});

test("the page offers to forget closed pages when they block the server", async (t) => {
  let blocked = true;
  await withApplication(
    t,
    (request, next) => {
      if (request.path === "/api/pages/forget") {
        blocked = false;
        return Response.json(null);
      }
      if (request.path === "/api/queue" && blocked) {
        return Response.json({ code: "preview_unreleased", error: "a page is gone" }, { status: 503 });
      }
      return next();
    },
    async ({ click, element, requests, credentials }) => {
      await click("connect");
      assert.equal(element("forget-pages").hidden, true);
      await click("queue");
      assert.equal(element("error").textContent, "a page is gone");
      assert.equal(element("forget-pages").hidden, false);
      await click("forget-pages");
      assert.equal(element("error").textContent, "");
      assert.equal(element("forget-pages").hidden, true);
      assert.deepEqual(requests.find(({ path }) => path === "/api/pages/forget").body, { open: credentials.realm });
      await click("queue");
      assert.match(element("status").textContent, /: queued$/);
    },
  );
});

test("a reply from a previous visit to a task cannot populate the current result", async (t) => {
  const original = Promise.withResolvers();
  let observations = 0;
  await withApplication(
    t,
    ({ path, url }, next) => {
      if (path !== "/api/tasks") return next();
      if (++observations === 1) return original.promise;
      return Response.json(taskView(url.searchParams.get("id")));
    },
    async ({ click, element, selectTask }) => {
      selectTask("same-task");
      const observing = click("observe");
      await until(() => observations === 1, "original observation was not requested");
      selectTask("another-task");
      selectTask("same-task");
      original.resolve(Response.json(taskView("same-task")));
      await observing;
      assert.doesNotMatch(element("status").textContent, /completed/);
      assert.equal(element("binding").textContent, "No task loaded");

      await click("observe");
      assert.equal(element("status").textContent, "same-task: completed");
    },
  );
});
