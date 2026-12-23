import { setImmediate } from "node:timers/promises";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { defineUnit, type Lifetime, type Unit } from "@frame/sdk";
import { callbackFailures } from "../../../../scripts/testdata/callback-observation.test.fixture.js";
import type { Poll } from "../protocol.generated.js";
import { ControlPump, type PumpOptions } from "./pump.js";
import { fixture, hostControl, idle, plan } from "./runtime.test.fixture.js";

type SetupResult = Record<string, never>;

/** A Host that lists one plan for each unit until its execution has settled. */
function pumpFixture(units: readonly Unit[] = [], options: Partial<PumpOptions> = {}) {
  const f = fixture(Object.fromEntries(units.map((unit) => [unit.id, unit])));
  f.listed.plans = units.map(({ id }) => plan(id, id));
  const onError = vi.fn<(error: unknown) => unknown>();
  return { ...f, onError, pump: new ControlPump(f.runtime, { preparationCapacity: 2, onError, ...options }) };
}

/** A unit whose setup lasts until the test finishes it. */
function slowUnit(id: string) {
  const started = Promise.withResolvers<AbortSignal>();
  const finish = Promise.withResolvers<SetupResult>();
  const setup = vi.fn(({ lifetime }: { lifetime: Lifetime }) => {
    started.resolve(lifetime.signal);
    return finish.promise;
  });
  return {
    unit: defineUnit({ id, imports: {}, exports: {}, setup }),
    setup,
    started: started.promise,
    finish: () => finish.resolve({}),
  };
}

describe("reading the Host", () => {
  it("prepares what fits, then waits, and reads the rest once a preparation ends", async () => {
    const [first, second] = [slowUnit("first"), slowUnit("second")];
    const f = pumpFixture([first.unit, second.unit], { preparationCapacity: 1 });
    void f.pump.run();
    await first.started;
    await vi.waitFor(() =>
      expect(f.host.poll).toHaveBeenLastCalledWith({ after: idle.revision }, expect.any(AbortSignal)),
    );
    expect(f.host.poll).toHaveBeenCalledTimes(2);
    expect(second.setup).not.toHaveBeenCalled();
    first.finish();
    await second.started;
    second.finish();
    await vi.waitFor(() => expect(f.reports).toHaveLength(2));
    expect(first.setup).toHaveBeenCalledOnce();
    await f.pump.close();
  });

  it("ends a preparation that a later projection fences", async () => {
    const slow = slowUnit("slow");
    const f = pumpFixture([slow.unit]);
    await f.pump.synchronize();
    const signal = await slow.started;
    await f.pump.synchronize();
    expect(slow.setup).toHaveBeenCalledOnce();
    f.listed.fences = [{ executionId: "slow" }];
    await f.pump.synchronize();
    expect(signal.aborted).toBe(true);
    slow.finish();
    await vi.waitFor(() => expect(f.exits).toEqual([{ executionId: "slow" }]));
    expect(f.host.ready).not.toHaveBeenCalled();
    await f.pump.close();
  });

  it("states an exit at once while the Host holds a read", async () => {
    let end!: () => void;
    const ending = defineUnit({
      id: "ending",
      imports: {},
      exports: {},
      setup({ lifetime }) {
        end = () => void lifetime.beginClose();
        return {};
      },
    });
    const f = pumpFixture([ending]);
    void f.pump.run();
    await vi.waitFor(() => expect(f.host.poll).toHaveBeenCalledTimes(2));
    end();
    await vi.waitFor(() => expect(f.exits).toEqual([{ executionId: "ending" }]));
    expect(f.host.poll).toHaveBeenCalledTimes(2);
    await f.pump.close();
  });

  it("reports a failed setup once and prepares it no more while its exit is unacknowledged", async () => {
    const failure = new Error("setup failed after it had reserved a resource");
    const released = vi.fn();
    const setup = vi.fn(({ lifetime }: { lifetime: Lifetime }): SetupResult => {
      lifetime.cleanup(released);
      throw failure;
    });
    const f = pumpFixture([defineUnit({ id: "failing", imports: {}, exports: {}, setup })]);
    const acknowledgement = Promise.withResolvers<void>();
    f.host.prove.mockReturnValueOnce(acknowledgement.promise);
    await f.pump.synchronize();
    await vi.waitFor(() => expect(f.host.prove).toHaveBeenCalledOnce());
    await f.pump.synchronize();
    await f.pump.synchronize();
    acknowledgement.resolve();
    await f.pump.close();
    expect(setup).toHaveBeenCalledOnce();
    expect(released).toHaveBeenCalledOnce();
    expect(f.onError.mock.calls).toEqual([[failure]]);
    expect(f.host.ready).not.toHaveBeenCalled();
  });

  it.each(["reply", "failure"])("ignores the late %s of a read whose channel was replaced", async (outcome) => {
    const f = pumpFixture([slowUnit("current").unit]);
    const late = Promise.withResolvers<Poll>();
    f.host.poll.mockReturnValueOnce(late.promise);
    const reading = f.pump.synchronize();
    await f.runtime.reconnect(hostControl(f.host));
    if (outcome === "reply") late.resolve({ ...idle, sealed: true });
    else late.reject(new Error("retired transport failed"));
    await reading;
    expect(f.runtime.connection).toBe("connected");
    expect(f.host.admit).not.toHaveBeenCalled();
    expect(f.onError).not.toHaveBeenCalled();
    await f.pump.close();
  });
});

describe("closing", () => {
  it("cancels a pending setup and joins it before it states the exit", async () => {
    const slow = slowUnit("slow");
    const f = pumpFixture([slow.unit]);
    void f.pump.run();
    const signal = await slow.started;
    const closing = f.pump.close();
    expect(signal.aborted).toBe(true);
    await setImmediate();
    expect(f.host.prove).not.toHaveBeenCalled();
    slow.finish();
    await closing;
    expect(f.exits).toEqual([{ executionId: "slow" }]);
    expect(f.host.ready).not.toHaveBeenCalled();
    expect(f.onError).not.toHaveBeenCalled();
  });

  it("does not wait for the error observer that asked for it", async () => {
    const closed = Promise.withResolvers<void>();
    const f = pumpFixture([], { onError: () => f.pump.close().then(closed.resolve) });
    f.host.poll.mockRejectedValueOnce(new Error("poll failed"));
    void f.pump.run();
    await closed.promise;
    expect(f.runtime.connection).toBe("closed");
  });
});

describe("the application's error observer", () => {
  it("is called with its receiver", async () => {
    const failure = new Error("poll failed");
    class Options implements PumpOptions {
      readonly preparationCapacity = 1;
      readonly #reported = Promise.withResolvers<unknown>();

      get reported() {
        return this.#reported.promise;
      }
      onError(error: unknown) {
        this.#reported.resolve(error);
      }
    }
    const options = new Options();
    const f = pumpFixture();
    f.host.poll.mockRejectedValueOnce(failure);
    const pump = new ControlPump(f.runtime, options);
    void pump.run();
    expect(await options.reported).toBe(failure);
    await pump.close();
  });

  it.each(callbackFailures)("reports its own $name to the platform without stopping anything", async ({ fail }) => {
    const reportError = vi.fn();
    vi.stubGlobal("reportError", reportError);
    onTestFinished(() => void vi.unstubAllGlobals());
    const failure = new Error("observer failed");
    const next = defineUnit({ id: "next", imports: {}, exports: {}, setup: () => ({}) });
    const f = pumpFixture([next], { onError: () => fail(failure) });
    f.host.poll.mockRejectedValueOnce(new Error("poll failed"));
    void f.pump.run();
    await vi.waitFor(() => expect(f.reports).toHaveLength(1));
    await f.pump.close();
    expect(reportError.mock.calls).toEqual([[failure]]);
  });
});
