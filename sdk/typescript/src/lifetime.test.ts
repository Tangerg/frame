import { setImmediate } from "node:timers/promises";
import { describe, expect, it } from "vitest";
import { Lifetime } from "./lifetime";
import { expectCollected } from "../../../scripts/testdata/retention.test.fixture.js";

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  const promise = new Promise<T>((yes) => {
    resolve = yes;
  });
  return { promise, resolve };
}

describe("structured lifetime", () => {
  it.each(["parent", "sibling"] as const)(
    "seals child admission before a %s abort handler reenters",
    async (source) => {
      const parent = new Lifetime("parent");
      const sibling = parent.branch("sibling");
      const child = parent.branch("child");
      const work = deferred<void>();
      const running = child.run(() => work.promise);
      const attempted: string[] = [];
      const signal = source === "parent" ? parent.signal : sibling.signal;
      signal.addEventListener("abort", () => {
        for (const [name, enter] of [
          ["run", () => child.run(() => attempted.push("dispatched"))],
          ["branch", () => child.branch("late")],
          ["cleanup", () => child.cleanup(() => {})],
        ] as const) {
          expect(enter).toThrow("accepts no more work");
          attempted.push(name);
        }
      });
      const exit = parent.beginClose();
      expect(attempted).toEqual(["run", "branch", "cleanup"]);
      expect(exit.outcome.status).toBe("unconfirmed");
      work.resolve();
      await running;
      expect((await exit.wait()).status).toBe("released");
    },
  );

  it("registers work before reentrant close and joins it", async () => {
    const owner = new Lifetime("owner");
    const finished = deferred<number>();
    const order: string[] = [];
    owner.cleanup(() => {
      order.push("cleanup");
    });
    const task = owner.run(() => {
      owner.beginClose();
      order.push("task");
      return finished.promise;
    });
    expect(() => owner.run(() => 2)).toThrow("accepts no more work");
    await setImmediate();
    expect(order).toEqual(["task"]);
    finished.resolve(3);
    expect(await task).toBe(3);
    expect((await owner.wait()).status).toBe("released");
    expect(order).toEqual(["task", "cleanup"]);
  });

  it("preserves earlier resources until late proof and never replays cleanup", async () => {
    const owner = new Lifetime("owner");
    const order: string[] = [];
    owner.cleanup(() => {
      order.push("provider");
    }, "provider");
    const failed = owner.cleanup(() => {
      order.push("consumer");
      throw new Error("resource remains alive");
    }, "consumer");
    const exit = owner.beginClose();
    const first = await owner.close();
    expect(first.status).toBe("unconfirmed");
    expect(first.pending).toEqual(["provider", "consumer"]);
    expect(first.failures).toEqual([{ phase: "cleanup", label: "consumer", detail: "Error: resource remains alive" }]);
    expect(owner.beginClose()).toBe(exit);
    expect(order).toEqual(["consumer"]);
    failed.confirmReleased("original-resource:terminated");
    expect((await exit.wait()).status).toBe("released");
    expect(first.status).toBe("unconfirmed");
    expect(order).toEqual(["consumer", "provider"]);
    await owner.close();
    failed.confirmReleased("original-resource:terminated");
    expect(order).toEqual(["consumer", "provider"]);
  });

  const dependentOn = (owner: Lifetime) => {
    const dependent = new Lifetime("dependent");
    dependent.dependsOn(owner);
    return dependent;
  };
  const holders: [string, (owner: Lifetime) => Lifetime][] = [
    ["itself", (owner) => owner],
    ["a branch", (owner) => owner.branch("branch")],
    ["a dependent", dependentOn],
  ];
  it.each(holders)("closes on once a release is confirmed in %s", async (_name, open) => {
    const owner = new Lifetime("owner");
    const holder = open(owner);
    const cleaning = deferred<void>();
    holder.cleanup(() => cleaning.promise, "provider");
    const consumer = holder.cleanup(() => ({ status: "unconfirmed" }), "consumer");
    holder.beginClose();
    expect((await owner.close()).status).toBe("unconfirmed");
    consumer.confirmReleased("the consumer has stopped");
    const closing = owner.close();
    cleaning.resolve();
    expect((await closing).status).toBe("released");
  });

  it("does not settle while a branch closes on", async () => {
    const owner = new Lifetime("owner");
    const [first, second] = [deferred<void>(), deferred<void>()];
    const dependent = dependentOn(owner);
    dependent.cleanup(() => first.promise);
    dependent.beginClose();
    const branch = owner.branch("branch");
    branch.cleanup(() => second.promise, "provider");
    const consumer = branch.cleanup(() => ({ status: "unconfirmed" }), "consumer");
    const closing = owner.close();
    expect((await branch.close()).status).toBe("unconfirmed");
    consumer.confirmReleased("the consumer has stopped");
    first.resolve();
    await dependent.wait();
    await setImmediate();
    second.resolve();
    expect((await closing).status).toBe("released");
  });

  it("finishes independent branches while retaining a failed branch and parent dependencies", async () => {
    const owner = new Lifetime("owner");
    const order: string[] = [];
    owner.cleanup(() => {
      order.push("parent-provider");
    });
    const first = owner.branch("first");
    const second = owner.branch("second");
    const resource = first.cleanup(() => ({ status: "unconfirmed" }), "first-resource");
    second.cleanup(() => {
      order.push("second");
    });
    expect((await owner.close()).status).toBe("unconfirmed");
    expect(order).toEqual(["second"]);
    resource.confirmReleased("late-release");
    expect((await owner.wait()).status).toBe("released");
    expect(order).toEqual(["second", "parent-provider"]);
  });

  it("broadcasts cancellation before waiting and does not cancel exit with a waiter", async () => {
    const owner = new Lifetime("owner");
    const a = owner.branch("a");
    const b = owner.branch("b");
    const gate = deferred<void>();
    const observed: string[] = [];
    a.run((signal) => {
      signal.addEventListener("abort", () => {
        observed.push("a");
      });
      return gate.promise;
    });
    b.run((signal) => {
      signal.addEventListener("abort", () => {
        observed.push("b");
      });
      return gate.promise;
    });
    const waiter = new AbortController();
    const waiting = owner.wait(waiter.signal);
    expect(observed).toEqual(["a", "b"]);
    waiter.abort(new Error("stop observing"));
    await expect(waiting).rejects.toThrow("stop observing");
    gate.resolve();
    expect((await owner.wait()).status).toBe("released");
  });

  it("separates released resources with errors from unconfirmed release", async () => {
    const owner = new Lifetime("owner");
    owner.cleanup(() => ({ status: "released", evidence: "closed", error: new Error("post-close reporting failed") }));
    const report = await owner.close();
    expect(report.status).toBe("released");
    expect(report.pending).toEqual([]);
    expect(report.failures).toEqual([
      { phase: "cleanup", label: "resource", detail: "Error: post-close reporting failed" },
    ]);
  });

  it("returns a borrowed operation's error without recording it as a close failure", async () => {
    const owner = new Lifetime("owner");
    const acquired = await owner.acquire(
      "borrow",
      () => 42,
      () => {},
    );
    const error = new Error("borrower failed");
    await expect(
      acquired.with(() => {
        throw error;
      }),
    ).rejects.toBe(error);
    expect(await acquired.close()).toMatchObject({ status: "released", failures: [], omittedFailures: 0 });
    await owner.wait();
  });

  it("retains only actual provider dependencies when one consumer cannot exit", async () => {
    const provider = new Lifetime("provider");
    const consumer = new Lifetime("consumer");
    const independent = new Lifetime("independent");
    consumer.dependsOn(provider);
    const order: string[] = [];
    provider.cleanup(() => {
      order.push("provider");
    });
    independent.cleanup(() => {
      order.push("independent");
    });
    const held = consumer.cleanup(() => ({ status: "unconfirmed" }));
    consumer.beginClose();
    provider.beginClose();
    independent.beginClose();
    expect((await provider.close()).status).toBe("unconfirmed");
    expect((await independent.wait()).status).toBe("released");
    expect(order).toEqual(["independent"]);
    held.confirmReleased("original owner released the resource");
    await provider.wait();
    expect(order).toEqual(["independent", "provider"]);
  });

  it("refuses dependencies that would deadlock an ancestor's exit", async () => {
    const parent = new Lifetime("parent");
    const child = parent.branch("child");
    const outside = new Lifetime("outside");
    expect(() => parent.dependsOn(child)).toThrow("parent cannot depend on child, which depends on it");
    parent.dependsOn(outside);
    expect(() => outside.dependsOn(child)).toThrow("which depends on it");
    const outcomes = await Promise.all([parent.wait(), outside.wait()]);
    expect(outcomes.map((outcome) => outcome.status)).toEqual(["released", "released"]);
  });

  it("checks deep owner graphs without a call stack limit", async () => {
    const root = new Lifetime("root");
    let leaf = root;
    for (let i = 0; i < 4096; i++) {
      leaf = leaf.branch("child");
    }
    expect(() => root.dependsOn(leaf)).toThrow("which depends on it");
    const provider = new Lifetime("provider");
    root.dependsOn(provider);
    expect((await root.wait()).status).toBe("released");
    expect((await provider.wait()).status).toBe("released");
  });

  it("joins running cleanup and accepts proof delivered from the settlement observer", async () => {
    const owner = new Lifetime("reentrant release");
    const order: string[] = [];
    const provider = owner.cleanup(() => ({ status: "unconfirmed" }), "provider");
    const consumer = owner.cleanup(async () => {
      consumer.confirmReleased("consumer stopped");
      await Promise.resolve();
      order.push("cleanup finished");
    });
    const exit = owner.beginClose();
    exit.subscribe((outcome) => {
      order.push(outcome.status);
      if (outcome.status === "unconfirmed") provider.confirmReleased("provider stopped");
    });
    expect((await exit.wait()).status).toBe("released");
    expect(order).toEqual(["cleanup finished", "unconfirmed", "released"]);
  });

  it("rejects capacity before dispatch without evicting unresolved work", async () => {
    const owner = new Lifetime("owner", { tasks: 1, resources: 2 });
    const gate = deferred<void>();
    owner.run(() => gate.promise);
    expect(() =>
      owner.run(() => {
        throw new Error("not dispatched");
      }),
    ).toThrow("owner already runs 1 tasks");
    owner.cleanup(() => ({ status: "unconfirmed" }));
    owner.branch("part");
    expect(() => owner.cleanup(() => {})).toThrow("owner already owns 2 resources");
    expect(() => owner.branch("excess")).toThrow("owner already owns 2 resources");
    gate.resolve();
    expect((await owner.close()).status).toBe("unconfirmed");
  });
});

it("releases cancelled waiters while exit evidence is still outstanding", async () => {
  const owner = new Lifetime("long-lived");
  const resource = owner.cleanup(() => ({ status: "unconfirmed" }));
  await owner.close();
  const waiting = owner.wait();
  const discarded = async () => {
    const cancel = new AbortController();
    const weak = new WeakRef(cancel.signal);
    const wait = owner.wait(cancel.signal);
    cancel.abort("no longer observing");
    await wait.catch(() => {});
    return weak;
  };
  await expectCollected({ signal: await discarded() });
  resource.confirmReleased("original exit");
  expect((await waiting).status).toBe("released");
});

it("keeps the confirmation handle without keeping a spent callback or a released owner", async () => {
  const { proof, exit, callback, owner } = await pendingCleanup();
  await expectCollected({ callback });
  proof.confirmReleased("external release");
  expect((await exit.wait()).status).toBe("released");
  await expectCollected({ owner });
  proof.confirmReleased("repeated evidence");
});

async function pendingCleanup() {
  const owner = new Lifetime("proof owner");
  const bytes = new Uint8Array(1 << 20);
  const proof = owner.cleanup(() => ({ status: "unconfirmed", evidence: String(bytes.length) }));
  const exit = owner.beginClose();
  expect((await exit.settled()).status).toBe("unconfirmed");
  return { proof, exit, callback: new WeakRef(bytes), owner: new WeakRef(owner) };
}

it("lets a child exit outlive its abandoned tree without republishing the same parent outcome", async () => {
  const { parent, exit, observations } = await abandonedTree();
  await expectCollected({ parent });
  expect(observations).toEqual(["unconfirmed"]);
  expect(exit.outcome.pending).toEqual(["external"]);
});

async function abandonedTree() {
  const parent = new Lifetime("parent");
  const child = parent.branch("child");
  child.cleanup(() => ({ status: "unconfirmed" }), "external");
  const observations: string[] = [];
  const exit = parent.beginClose();
  exit.subscribe((outcome) => observations.push(outcome.status));
  expect((await exit.settled()).pending).toEqual(["child:child"]);
  return { parent: new WeakRef(parent), exit: child.exit!, observations };
}

it("prevents a stale unsubscribe from detaching a later observation", async () => {
  const owner = new Lifetime("subscription");
  const seen: string[] = [];
  const observe = () => seen.push("released");
  const leave = owner.observeExit(observe);
  leave();
  owner.observeExit(observe);
  leave();
  await owner.wait();
  expect(seen).toEqual(["released"]);
});

it("detaches retained unsubscribe functions on cancellation and terminal publication", async () => {
  const { leave, stop, references } = await retiredObservers();
  await expectCollected(references);
  leave();
  stop();
});

async function retiredObservers() {
  const owner = new Lifetime("observations");
  const detached = new Uint8Array(1 << 20);
  const completed = new Uint8Array(1 << 20);
  const leave = owner.observeExit(() => detached.length);
  leave();
  const exit = owner.beginClose();
  const stop = exit.subscribe(() => completed.length);
  await exit.wait();
  return {
    leave,
    stop,
    references: { owner: new WeakRef(owner), detached: new WeakRef(detached), completed: new WeakRef(completed) },
  };
}
