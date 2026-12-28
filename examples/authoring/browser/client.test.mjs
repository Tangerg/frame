import assert from "node:assert/strict";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import { connect, sha256 } from "./dist/client.mjs";
import { controlPath, httpRequest } from "./src/contracts.generated.ts";

const sealRealmPath = httpRequest("sealRealm", {}).path;
const activatePath = httpRequest("activate", { unit: "converter" }).path;
const activityPath = httpRequest("activity", undefined).path;

const converter = { executionId: "converter-execution" };
const realm = "author-window";
const credentials = {
  realm,
  token: "author-credential",
  resumeToken: "author-resume-credential",
  maxMessageBytes: 1 << 20,
};

function json(value) {
  return Response.json(value);
}

function heldPoll(signal) {
  return new Promise((_resolve, reject) =>
    signal.addEventListener("abort", () => reject(signal.reason), { once: true }),
  );
}

function fixture(t, application, control) {
  const requests = [];
  const release = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    const path = new URL(url).pathname;
    requests.push({ path, ...options });
    if (path === controlPath) {
      const { method, input } = JSON.parse(options.body);
      const response = await control?.(method, input, options.signal);
      if (response !== undefined) return response;
      switch (method) {
        case "poll":
          if (input.after !== undefined) await heldPoll(options.signal);
          return json({ realm, revision: "0", sealed: false, plans: [], fences: [] });
        case "admit":
        case "ready":
        case "prove":
          return json(null);
        default:
          throw new Error(`unexpected control request: ${method}`);
      }
    }
    const response = await application?.(path, options);
    if (response !== undefined) return response;
    if (path === sealRealmPath) return new Response(null, { status: 204 });
    throw new Error(`unexpected application request: ${path}`);
  });
  const client = connect({ origin: "http://localhost:8080", credentials });
  t.after(async () => {
    for (const finish of release) {
      await finish();
    }
    await client.close();
  });
  return { client, requests, release };
}

test("close seals application admission, cancels requests, and joins their actual completion", async (t) => {
  const activation = Promise.withResolvers();
  const dispatched = Promise.withResolvers();
  const sealed = Promise.withResolvers();
  let reentrantClose;
  const { client, requests, release } = fixture(t, (path, options) => {
    if (path === activatePath) {
      options.signal.addEventListener(
        "abort",
        () => {
          reentrantClose = client.close();
        },
        { once: true },
      );
      dispatched.resolve(options.signal);
      return activation.promise;
    }
    if (path === sealRealmPath) sealed.resolve();
  });
  release.push(() => activation.resolve(json(converter)));
  const activating = client.activate("converter");
  const signal = await dispatched.promise;
  let closed = false;
  const closing = client.close();
  closing.then(() => {
    closed = true;
  });
  assert.equal(reentrantClose, closing);
  assert.equal(client.close(), closing);
  assert.equal(signal.aborted, true);
  await sealed.promise;
  await setImmediate();
  assert.equal(closed, false);
  await assert.rejects(client.activate("converter"), { code: "closed" });
  await assert.rejects(client.activity(), { code: "closed" });
  assert.equal(requests.filter(({ path }) => path === activatePath).length, 1);
  assert.equal(
    requests.some(({ path }) => path === activityPath),
    false,
  );

  activation.resolve(json(converter));
  assert.deepEqual(await activating, converter);
  await closing;
  assert.equal(client.session.connection, "closed");
  await assert.rejects(client.createConversion(converter, {}).run(), { code: "unavailable" });
  for (const request of requests) {
    assert.equal(request.headers.Authorization, `Bearer ${credentials.token}`);
  }
});

test("an incomplete activation reply cannot name the owner of a query", async (t) => {
  const replies = [new Response(null, { status: 204 }), json({})];
  const { client } = fixture(t, (path) => {
    if (path === activatePath) return replies.shift();
  });
  for (let attempt = 0; attempt < 2; attempt++) {
    await assert.rejects(client.activate("converter"), { code: "outcome_unknown" });
  }
});

test("the author credential stays on its bootstrap origin", async (t) => {
  const { client, requests } = fixture(t);
  const request = httpRequest("activity", undefined);
  await assert.rejects(client.request({ ...request, path: "https://other.example/activity" }), {
    message: "the path https://other.example/activity leads to another origin than http://localhost:8080",
  });
  assert.equal(
    requests.some(({ path }) => path === "/activity"),
    false,
  );
});

test("application ownership includes the response body after headers arrive", async (t) => {
  const dispatched = Promise.withResolvers();
  let body;
  let finished = false;
  const finish = () => {
    if (finished) return;
    finished = true;
    body.enqueue(new TextEncoder().encode('1,"cancelled":0}'));
    body.close();
  };
  const { client, release } = fixture(t, (path, options) => {
    if (path !== activityPath) return;
    const response = new Response(
      new ReadableStream({
        start(controller) {
          body = controller;
          body.enqueue(new TextEncoder().encode('{"started":'));
        },
      }),
    );
    dispatched.resolve(options.signal);
    return response;
  });
  release.push(finish);
  const activity = client.activity();
  const signal = await dispatched.promise;
  await setImmediate();
  let closed = false;
  const closing = client.close();
  closing.then(() => {
    closed = true;
  });
  assert.equal(signal.aborted, true);
  await setImmediate();
  assert.equal(closed, false);
  finish();
  assert.deepEqual(await activity, { started: 1, cancelled: 0 });
  await closing;
});

test("cancelling a dispatched activation reports an unknown outcome and still seals the Realm", async (t) => {
  const dispatched = Promise.withResolvers();
  const { client, requests } = fixture(t, (path, options) => {
    if (path !== activatePath) return;
    dispatched.resolve(options.signal);
    return new Promise((_resolve, reject) => {
      options.signal.addEventListener("abort", () => reject(options.signal.reason), { once: true });
    });
  });
  const activating = client.activate("converter");
  const signal = await dispatched.promise;
  const cancelled = assert.rejects(activating, (error) => {
    assert.equal(error.code, "outcome_unknown");
    assert.equal(error.cause, signal.reason);
    return true;
  });
  await client.close();
  await cancelled;
  assert.equal(requests.filter(({ path }) => path === sealRealmPath).length, 1);
  assert.equal(client.session.connection, "closed");
});

for (const failure of ["lost acknowledgement", "invalid acknowledgement"]) {
  test(`${failure} of the seal lets the client close again`, async (t) => {
    let attempts = 0;
    const { client, requests } = fixture(t, (path) => {
      if (path !== sealRealmPath || ++attempts !== 1) return;
      if (failure === "lost acknowledgement") throw new Error("seal response was lost");
      return new Response("unexpected successful response", { status: 200 });
    });
    const closing = client.close();
    assert.equal(client.close(), closing);
    await assert.rejects(closing, { code: "outcome_unknown" });
    await client.close();
    assert.equal(attempts, 2);
    assert.equal(client.session.connection, "closed");
    for (const request of requests.filter(({ path }) => path === sealRealmPath)) {
      assert.equal(request.headers.Authorization, `Bearer ${credentials.token}`);
    }
  });
}

async function ownerFixture(t, control) {
  const module = new TextEncoder().encode(
    'export const units = [{id:"empty", imports:{}, exports:{}, setup(){return {}}}];',
  );
  const digest = await sha256(module);
  const owner = { executionId: "empty-execution" };
  const plan = {
    ...owner,
    unit: {
      source: { installationId: "author", release: digest, unitId: "empty" },
      configurationJson: "{}",
      module: { path: "/plugin.mjs", digest },
      imports: [],
      exports: [],
    },
  };
  const prepared = Promise.withResolvers();
  const f = fixture(
    t,
    (path) => {
      if (path === plan.unit.module.path) return new Response(module);
    },
    (method, input, signal) => {
      if (method === "poll" && input.after === undefined) {
        return json({ realm, revision: "1", sealed: false, plans: [plan], fences: [] });
      }
      if (method === "snapshot") return json({ reads: [], candidates: [] });
      if (method === "ready") prepared.resolve();
      return control(method, input, signal);
    },
  );
  await prepared.promise;
  return { ...f, owner };
}

const nothingSelected = { points: [], select: () => [] };

test("a query closes only when its Use is released", async (t) => {
  const { client, owner } = await ownerFixture(t, (method, input) => {
    if (method === "acquire") return json({ id: "use", owner: input.owner, objects: [] });
  });
  const task = client.query(owner, {
    ...nothingSelected,
    call: async (use) => use.lifetime.cleanup(() => ({ status: "unconfirmed" }), "preview window"),
  });
  const cleanup = await task.run();
  await assert.rejects(task.close(), {
    code: "close_unconfirmed",
    message: "the release of preview window is not confirmed",
  });
  cleanup.confirmReleased("the window is closed");
  await task.close();
});

test("a query that lost its Use closes only when the Host has withdrawn that", async (t) => {
  const asked = [];
  const acknowledgement = Promise.withResolvers();
  const { client, owner, release } = await ownerFixture(t, (method, input) => {
    if (method === "acquire") {
      asked.push(input.command);
      throw new Error("acquisition reply lost");
    }
    if (method !== "withdraw") return;
    asked.push(input);
    return acknowledgement.promise;
  });
  release.push(() => acknowledgement.resolve(json(null)));
  const task = client.query(owner, { ...nothingSelected, call: async () => {} });
  await assert.rejects(task.run(), { code: "outcome_unknown" });
  let closed = false;
  const closing = task.close().then(() => {
    closed = true;
  });
  await setImmediate();
  assert.equal(closed, false);
  acknowledgement.resolve(json(null));
  await closing;
  assert.deepEqual(asked, [asked[0], asked[0]]);
});

test("close keeps proof transport alive until the original execution is acknowledged", async (t) => {
  const proving = Promise.withResolvers();
  const acknowledgement = Promise.withResolvers();
  const { client, owner, release } = await ownerFixture(t, (method, input, signal) => {
    if (method !== "prove") return;
    proving.resolve({ proof: input, signal });
    return acknowledgement.promise;
  });
  release.push(() => acknowledgement.resolve(json(null)));
  let closed = false;
  const closing = client.close();
  closing.then(() => {
    closed = true;
  });
  const observed = await proving.promise;
  assert.deepEqual(observed.proof, owner);
  assert.equal(observed.signal.aborted, false);
  await setImmediate();
  assert.equal(closed, false);
  acknowledgement.resolve(json(null));
  await closing;
  assert.equal(observed.signal.aborted, true);
});
