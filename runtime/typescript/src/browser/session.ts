import { RealmError } from "./error.js";
import { Lifetime, type Awaitable, type ContractRef, type Unit } from "@frame/sdk";
import { readResponseBytes } from "@frame/sdk/browser";
import type { LocalPlan, PlannedUnit, Snapshot } from "../protocol.generated.js";
import { retryable } from "../retryable.js";
import type { HostControl } from "./control.js";
import { HTTPControl, type HTTPControlOptions } from "./http.js";
import { RealmModules, type ModuleLease } from "./modules.js";
import { ControlPump, type PumpOptions } from "./pump.js";
import { Runtime, type RuntimeOptions } from "./runtime.js";

export type RealmTransport = Omit<HTTPControlOptions, "lifetime">;
type OpenModule = (unit: PlannedUnit, signal: AbortSignal) => Promise<ModuleLease>;

export interface RealmOptions extends Pick<RuntimeOptions, "proofCapacity" | "remote">, PumpOptions {
  readonly transport: RealmTransport;
  readonly modules: { readonly maximumBytes: number } | OpenModule;
  /** An acknowledged Host seal and local release must both precede transport retirement. */
  seal?(): Promise<void>;
  /** Refresh the original Realm credential when a previous shutdown still needs acknowledgement. */
  resume?(): Promise<RealmTransport>;
  load?(plan: LocalPlan, owner: Lifetime, modules: Pick<RealmModules, "load" | "evaluate">): Awaitable<Unit>;
}

function moduleSource(transport: RealmTransport, source: RealmOptions["modules"]): OpenModule {
  if (typeof source === "function") return source;
  const { maximumBytes } = source;
  if (!Number.isSafeInteger(maximumBytes) || maximumBytes < 1)
    throw new TypeError("module size limit must be a positive safe integer");
  const origin = new URL(transport.endpoint).origin;
  return async (unit, signal) => {
    const url = new URL(unit.module.path, origin);
    if (url.origin !== origin) throw new RealmError("invalid_plan", "module path leaves the approved origin");
    const response = await fetch(url, { signal, redirect: "error", credentials: "omit" });
    if (!response.ok) throw new RealmError("unavailable", "approved module is unavailable");
    return { bytes: await readResponseBytes(response, maximumBytes), close() {} };
  };
}

/** One session owns module evaluation, control polling and exit evidence for its original Realm. */
export function connectRealm(options: RealmOptions) {
  const modules = new RealmModules(moduleSource(options.transport, options.modules));
  const transports = new Lifetime("browser realm control transports");
  const open = (transport: RealmTransport) => new HTTPControl({ ...transport, lifetime: transports });
  const runtime = new Runtime({
    control: open(options.transport),
    proofCapacity: options.proofCapacity,
    load: (plan, lifetime) => (options.load ? options.load(plan, lifetime, modules) : modules.load(plan, lifetime)),
    remote: (binding, lifetime) => options.remote(binding, lifetime),
  });
  const pump = new ControlPump(runtime, options);
  void pump.run();

  async function reconnect(transport: RealmTransport): Promise<void> {
    let idle: HostControl = open(transport);
    try {
      idle = await runtime.reconnect(idle);
      pump.wake();
    } finally {
      await idle.close();
    }
  }

  return {
    get connection() {
      return runtime.connection;
    },
    get pendingProofs() {
      return runtime.pendingProofs;
    },
    snapshot(points: readonly ContractRef[], signal?: AbortSignal): Promise<Snapshot> {
      return runtime.channel.control.request("snapshot", points, signal);
    },
    acquire: runtime.acquire.bind(runtime),
    acquireFrom: runtime.acquireFrom.bind(runtime),
    accept: runtime.accept.bind(runtime),
    route: runtime.route.bind(runtime),
    publication: runtime.publication.bind(runtime),
    flushProofs: runtime.flushProofs.bind(runtime),
    disconnect: runtime.disconnect.bind(runtime),
    reconnect,
    close: retryable(async () => {
      // An earlier attempt has already closed the Runtime and may have lost its Host since.
      if (runtime.connection === "closed" && options.resume) await reconnect(await options.resume());
      // Local exit and Host sealing have independent evidence. A rejected seal
      // cannot keep an already mounted unit alive or release its proof channel.
      const settled = await Promise.allSettled([(async () => options.seal?.())(), pump.close()]);
      const failures = settled.flatMap((result) => (result.status === "rejected" ? [result.reason] : []));
      if (failures.length === 1) throw failures[0];
      if (failures.length) throw new AggregateError(failures, "original Realm release did not complete");
      await transports.close();
    }),
  };
}
export type RealmSession = ReturnType<typeof connectRealm>;
