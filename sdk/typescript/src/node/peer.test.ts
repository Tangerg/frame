import { once } from "node:events";
import { PassThrough, Writable } from "node:stream";
import { setImmediate } from "node:timers/promises";
import { describe, expect, it, onTestFinished } from "vitest";
import { Peer } from "./peer.js";
import { MAX_REQUEST_SEQUENCE, wire, type Messages } from "./profile.generated.js";
import { silent } from "./session.test.fixture.js";

function connectedPeer() {
  const input = new PassThrough();
  const frames: Messages["request"][] = [];
  const output = new Writable({
    write(chunk, _encoding, done) {
      frames.push(JSON.parse(chunk.toString()));
      done();
    },
  });
  const peer = new Peer(input, output, silent);
  const running = peer.run(async () => true).catch((error: unknown) => error);
  onTestFinished(async () => {
    peer.stop();
    await running;
  });
  const reply = (id: string, result: unknown) => input.write(JSON.stringify({ id, result }) + "\n");
  return { peer, input, frames, reply, running };
}

describe("process request admission", () => {
  it.each([
    { method: "", params: {} },
    { method: wire.methods.call, params: null },
    { method: wire.methods.call, params: [] },
  ])("terminates a malformed request before dispatch ($method, $params)", async (request) => {
    const { input, frames, running } = connectedPeer();
    input.end(JSON.stringify({ id: "1", ...request }) + "\n");
    expect(await running).toBeInstanceOf(TypeError);
    expect(frames).toEqual([]);
  });

  it("admits the full request sequence and refuses its successor before dispatch", async () => {
    const input = new PassThrough();
    const peer = new Peer(input, new PassThrough(), silent);
    const calls: string[] = [];
    const running = peer.run(async (method) => {
      calls.push(method);
      return true;
    });
    for (const sequence of [MAX_REQUEST_SEQUENCE, MAX_REQUEST_SEQUENCE + 1n]) {
      input.write(JSON.stringify({ id: String(sequence), method: wire.methods.activate, params: {} }) + "\n");
    }
    input.end();
    await expect(running).rejects.toThrow("invalid request ID");
    expect(calls).toEqual([wire.methods.activate]);
  });

  it.each([
    { error: { code: "foreign", message: "unpublished failure" } },
    { error: { code: wire.errors.closed, message: 12 } },
    { error: { code: wire.errors.closed, message: "closed" }, result: true },
    { refusal: { code: "refused", message: "no", extra: true } },
  ])("retains an unknown outcome after a malformed reply %j", async (body) => {
    const { peer, input, frames, running } = connectedPeer();
    const pending = peer.request(wire.methods.call, {}, new AbortController().signal);
    input.write(JSON.stringify({ id: frames[0]!.id, ...body }) + "\n");
    await expect(pending).rejects.toMatchObject({ code: wire.errors.unknown, outcomeUnknown: true });
    expect(await running).toBeInstanceOf(TypeError);
  });

  it("closes the session after a write failure instead of reusing uncertain slots", async () => {
    const input = new PassThrough();
    const failure = new Error("write interrupted");
    const output = new Writable({
      write(_chunk, _encoding, done) {
        done(failure);
      },
    });
    const peer = new Peer(input, output, silent);
    const running = peer.run(async () => true).catch((error: unknown) => error);
    await expect(peer.request(wire.methods.call, {}, new AbortController().signal)).rejects.toMatchObject({
      outcomeUnknown: true,
      cause: failure,
    });
    expect(peer.signal.aborted).toBe(true);
    expect(input.destroyed).toBe(true);
    expect(output.destroyed).toBe(true);
    expect(() => peer.request(wire.methods.call, {}, new AbortController().signal)).toThrow(
      expect.objectContaining({ code: wire.errors.closed, outcomeUnknown: false }),
    );
    expect(await running).toBe(failure);
  });

  it("settles the original channel loss before notifying caller lifetimes", async () => {
    const { peer, running } = connectedPeer();
    const caller = new AbortController();
    peer.signal.addEventListener("abort", () => caller.abort(new Error("caller lifetime closed")), { once: true });
    const request = peer.request(wire.methods.call, {}, caller.signal);
    const failure = new Error("peer connection lost");
    peer.stop(failure);
    await expect(request).rejects.toMatchObject({ code: wire.errors.unknown, outcomeUnknown: true, cause: failure });
    expect(caller.signal.aborted).toBe(true);
    expect(await running).toBe(failure);
  });

  it("rejects a business refusal answering a chunk acknowledgement", async () => {
    const { peer, input, frames, running } = connectedPeer();
    const pending = peer.request(wire.methods.chunk, { stream: "token", value: "chunk" }, new AbortController().signal);
    input.write(JSON.stringify({ id: frames[0]!.id, refusal: { code: "quota", message: "no seats" } }) + "\n");
    await expect(pending).rejects.toMatchObject({ code: wire.errors.unknown, outcomeUnknown: true });
    expect(await running).toBeInstanceOf(TypeError);
  });

  it("settles pending calls with the incoming frame failure", async () => {
    const input = new PassThrough();
    const peer = new Peer(input, new PassThrough(), silent);
    const running = peer.run(async () => true).catch((error: unknown) => error);
    const request = peer.request(wire.methods.call, {}, new AbortController().signal).catch((error: unknown) => error);
    input.end('{"id":\n');
    const failure = await running;
    expect(failure).toBeInstanceOf(Error);
    expect(await request).toMatchObject({ code: wire.errors.unknown, cause: failure });
  });

  it("stops admitting frames buffered behind a request that closes the channel", async () => {
    const input = new PassThrough();
    const peer = new Peer(input, new PassThrough(), silent);
    const handled: unknown[] = [];
    const running = peer
      .run(async (_method, params) => {
        handled.push(params);
        peer.stop(new Error("handler closed the channel"));
        return true;
      })
      .catch((error: unknown) => error);
    input.end(
      [
        { id: "1", label: "first" },
        { id: "2", label: "second" },
      ]
        .map(({ id, label }) => JSON.stringify({ id, method: wire.methods.call, params: { label } }))
        .join("\n") + "\n",
    );
    await running;
    expect(handled).toEqual([{ label: "first" }]);
  });

  it("frees the slot of a request before its reply has drained", async () => {
    const input = new PassThrough();
    const replied = Promise.withResolvers<void>();
    const peer = new Peer(input, new Writable({ write: () => replied.resolve() }), silent);
    let dispatched = 0;
    const running = peer.run(async (_method, _params, signal) => {
      if (++dispatched > 1) await once(signal, "abort");
      return true;
    });
    const send = (id: number) =>
      input.write(JSON.stringify({ id: String(id), method: wire.methods.call, params: {} }) + "\n");
    for (let id = 1; id <= wire.maxInFlight; id++) {
      send(id);
    }
    await replied.promise;
    send(wire.maxInFlight + 1);
    await setImmediate();
    expect(dispatched).toBe(wire.maxInFlight + 1);
    peer.stop();
    await running;
  });

  it("retains cancelled dispatched slots until their original replies arrive", async () => {
    const { peer, frames, reply } = connectedPeer();
    const owner = new AbortController();
    const first = peer.request(wire.methods.call, {}, owner.signal);
    const cancelled = expect(first).rejects.toMatchObject({ code: wire.errors.cancelled, outcomeUnknown: true });
    owner.abort(new Error("caller stopped waiting"));
    await cancelled;
    const accepted: Promise<unknown>[] = [];
    for (let index = 1; index < wire.maxInFlight; index++) {
      accepted.push(peer.request(wire.methods.call, {}, new AbortController().signal));
    }
    expect(() => peer.request(wire.methods.call, {}, new AbortController().signal)).toThrow(
      expect.objectContaining({ code: wire.errors.capacity, outcomeUnknown: false }),
    );
    for (const frame of frames) {
      if (frame.id) reply(frame.id, true);
    }
    await Promise.all(accepted);
    const next = peer.request(wire.methods.call, {}, new AbortController().signal);
    reply(String(wire.maxInFlight + 1), true);
    await expect(next).resolves.toBe(true);
  });
});
