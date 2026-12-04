import { FrameError, Lifetime, type Awaitable, type Unit } from "../index.js";
import type {
  LocalPlan,
  PlannedUnit,
  SnapshotRequest,
} from "../protocol.generated.js";
import { observeCallback } from "../callback-observation.js";
import { HTTPControl, type HTTPControlOptions } from "./http.js";
import { RealmModules, type ModuleLease } from "./modules.js";
import { ControlPump, type PumpOptions } from "./pump.js";
import { readResponseBytes } from "./response.js";
import { Runtime, type RuntimeOptions } from "./runtime.js";

export type RealmTransport = Omit<HTTPControlOptions, "lifetime">;
type OpenModule = (
  unit: PlannedUnit,
  signal: AbortSignal,
) => Promise<ModuleLease>;

export interface RealmOptions
  extends
    Pick<RuntimeOptions, "authority" | "realm" | "proofCapacity" | "remote">,
    PumpOptions {
  readonly transport: RealmTransport;
  readonly modules: { readonly maximumBytes: number } | OpenModule;
  /** An acknowledged Host seal and local release must both precede transport retirement. */
  seal?(): Promise<void>;
  /** Refresh the original Realm credential when a previous shutdown still needs acknowledgement. */
  resume?(): Promise<RealmTransport>;
  load?(
    plan: LocalPlan,
    owner: Lifetime,
    modules: Pick<RealmModules, "load" | "evaluate">,
  ): Awaitable<Unit>;
}

function moduleSource(
  transport: RealmTransport,
  source: RealmOptions["modules"],
): OpenModule {
  if (typeof source === "function") return source;
  const { maximumBytes } = source;
  if (!Number.isSafeInteger(maximumBytes) || maximumBytes < 1)
    throw new TypeError("module size limit must be a positive safe integer");
  const origin = new URL(transport.endpoint).origin;
  return async (unit, signal) => {
    const url = new URL(unit.module.path, origin);
    if (url.origin !== origin)
      throw new FrameError(
        "invalid_plan",
        "module path leaves the approved origin",
      );
    const response = await fetch(url, {
      signal,
      redirect: "error",
      credentials: "omit",
    });
    if (!response.ok)
      throw new FrameError("unavailable", "approved module is unavailable");
    return {
      bytes: await readResponseBytes(response, maximumBytes),
      close() {},
    };
  };
}

/** One session owns module evaluation, control polling and exit evidence for its original Realm. */
export function connectRealm(options: RealmOptions) {
  const load = options.load?.bind(options);
  const seal = options.seal?.bind(options);
  const resume = options.resume?.bind(options);
  const report = options.onError.bind(options);
  const modules = new RealmModules(
    moduleSource(options.transport, options.modules),
  );
  const owner = new Lifetime("browser realm control channels");
  const control = new HTTPControl({ ...options.transport, lifetime: owner });
  const runtime = new Runtime({
    ...options,
    control,
    load: load
      ? (plan, lifetime) => load(plan, lifetime, modules)
      : (plan, lifetime) => modules.load(plan, lifetime),
  });
  const pump = new ControlPump(runtime, options);
  const controls = new Set([control]);
  const replacing = new Map<HTTPControl, Promise<void>>();
  let closing: Promise<void> | undefined;
  let observerFailure: { error: unknown } | undefined;
  const pumping = pump.run().catch((error) =>
    observeCallback(report, error, (reason) => {
      observerFailure = { error: reason };
    }),
  );

  async function retire(channel: HTTPControl) {
    const outcome = await channel.close();
    if (outcome.status !== "released")
      throw new FrameError(
        "close_unconfirmed",
        "control channel release is unconfirmed",
      );
    controls.delete(channel);
  }

  async function replace(channel: HTTPControl) {
    const failures: unknown[] = [];
    try {
      await runtime.reconnect(channel);
    } catch (error) {
      failures.push(error);
    }
    replacing.delete(channel);
    const retired = await Promise.allSettled(
      [...controls]
        .filter((c) => c !== runtime.control && !replacing.has(c))
        .map(retire),
    );
    for (const result of retired)
      if (result.status === "rejected") failures.push(result.reason);
    if (failures.length === 1) throw failures[0];
    if (failures.length)
      throw new AggregateError(failures, "control channel replacement failed");
  }

  function reconnect(transport: RealmTransport): Promise<void> {
    const channel = new HTTPControl({ ...transport, lifetime: owner });
    controls.add(channel);
    const work = Promise.withResolvers<void>();
    replacing.set(channel, work.promise);
    replace(channel).then(work.resolve, work.reject);
    return work.promise;
  }

  async function shutdown() {
    if (runtime.connection === "closed" && resume)
      await reconnect(await resume());
    // Local exit and Host sealing have independent evidence. A rejected seal
    // cannot keep an already mounted unit alive or release its proof channel.
    const settled = await Promise.allSettled([
      Promise.resolve().then(seal),
      pump.close(),
    ]);
    const failures = settled.flatMap((result) =>
      result.status === "rejected" ? [result.reason] : [],
    );
    if (failures.length === 1) throw failures[0];
    if (failures.length)
      throw new AggregateError(
        failures,
        "original Realm release did not complete",
      );

    await Promise.allSettled(replacing.values());
    await pumping;
    if (runtime.pendingProofs.length)
      throw new FrameError(
        "close_unconfirmed",
        "original Realm still has unacknowledged proofs",
      );
    const outcome = await owner.close();
    if (outcome.status !== "released")
      throw new FrameError(
        "close_unconfirmed",
        "Realm control transport has not released",
      );
    controls.clear();
    if (observerFailure) throw observerFailure.error;
  }

  return {
    get authority() {
      return runtime.authority;
    },
    get realm() {
      return runtime.realm;
    },
    get connection() {
      return runtime.connection;
    },
    get pendingProofs() {
      return runtime.pendingProofs;
    },
    prepare: runtime.prepare.bind(runtime),
    acquire: runtime.acquire.bind(runtime),
    acquireFrom: runtime.acquireFrom.bind(runtime),
    accept: runtime.accept.bind(runtime),
    publish: runtime.publish.bind(runtime),
    route: runtime.route.bind(runtime),
    hasPendingAcquisition: runtime.hasPendingAcquisition.bind(runtime),
    flushProofs: runtime.flushProofs.bind(runtime),
    disconnect: runtime.disconnect.bind(runtime),
    synchronize: pump.synchronize.bind(pump),
    snapshot(request: SnapshotRequest, signal?: AbortSignal) {
      return runtime.control.snapshot(request, signal);
    },
    closeSnapshot(id: string, signal?: AbortSignal) {
      return runtime.control.closeSnapshot(id, signal);
    },
    async reconnect(transport: RealmTransport) {
      if (closing) throw new FrameError("closed", "Realm session is closing");
      return reconnect(transport);
    },
    close(): Promise<void> {
      if (closing) return closing;
      const work = Promise.withResolvers<void>();
      closing = work.promise.catch((error) => {
        closing = undefined;
        throw error;
      });
      shutdown().then(work.resolve, work.reject);
      return closing;
    },
  };
}
export type RealmSession = ReturnType<typeof connectRealm>;
