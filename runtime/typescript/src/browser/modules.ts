import { RealmError } from "./error.js";
import { type Awaitable, type Cleanup, type Lifetime, type Release, type Unit } from "@frame/sdk";
import type { LocalPlan, PlannedUnit } from "../protocol.generated.js";
import { observePromise } from "../promise-observation.js";

export interface ModuleLease {
  readonly bytes: Uint8Array<ArrayBuffer>;
  readonly closed?: Promise<void>;
  close(released: Cleanup): Awaitable<void | Release>;
}

interface Evaluation {
  readonly promise: Promise<Record<string, unknown>>;
  leases: number;
  retired: boolean;
}

let blobModules: Promise<boolean> | undefined;

// Node imports data URLs but no Blob URLs. A browser parses a data URL on the
// calling task.
function importsBlobModules(): Promise<boolean> {
  blobModules ??= (async () => {
    const url = URL.createObjectURL(new Blob(["export {}"], { type: "text/javascript" }));
    try {
      await import(/* @vite-ignore */ url);
      return true;
    } catch {
      return false;
    } finally {
      URL.revokeObjectURL(url);
    }
  })();
  return blobModules;
}

function moduleURL(bytes: Uint8Array<ArrayBuffer>, blob: boolean): string {
  if (blob) return URL.createObjectURL(new Blob([bytes], { type: "text/javascript" }));
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return `data:text/javascript;base64,${btoa(binary)}`;
}

export class RealmModules {
  readonly #open: (unit: PlannedUnit, signal: AbortSignal) => Promise<ModuleLease>;
  readonly #evaluated = new Map<string, Evaluation>();
  readonly #releases = new Map<string, string>();

  constructor(open: (unit: PlannedUnit, signal: AbortSignal) => Promise<ModuleLease>) {
    this.#open = open;
  }

  async evaluate(plan: LocalPlan, owner: Lifetime): Promise<Readonly<Record<string, unknown>>> {
    owner.assertOpen();
    const { unit } = plan;
    const { installationId: installation, release } = unit.source;
    const { path, digest } = unit.module;
    const reload = (reason: string, cause?: unknown) =>
      new RealmError("reload_required", `load the page again to run the module ${path}: ${reason}`, { cause });
    const evaluated = () => {
      const running = this.#releases.get(installation) ?? release;
      if (running !== release) throw reload(`the page has already run release ${running} of ${installation}`);
      const current = this.#evaluated.get(digest);
      if (current?.retired) throw reload("nothing in the page uses it any more");
      return current;
    };
    evaluated();
    let lease: Pick<ModuleLease, "close"> | undefined;
    let evaluation: Evaluation | undefined;
    const retire = () => {
      if (!lease) return;
      lease = undefined;
      if (evaluation) {
        evaluation.leases--;
        if (!evaluation.leases) evaluation.retired = true;
      }
    };
    const cleanup = owner.cleanup(async () => {
      if (!lease) return;
      const result = await lease.close({
        confirmReleased(evidence) {
          cleanup.confirmReleased(evidence);
          retire();
        },
      });
      if (result === undefined || result.status === "released") {
        retire();
      }
      return result;
    }, `module ${path}`);
    const bytes = await owner.run(async (signal) => {
      const captured = await this.#open(unit, signal);
      lease = captured;
      const held = { close: captured.close.bind(captured) };
      lease = held;
      const bytes = new Uint8Array(captured.bytes);
      const closed = captured.closed;
      if (closed) {
        const ended = () => {
          if (lease === held) owner.beginClose();
        };
        void closed.then(ended, ended);
      }
      return bytes;
    });
    owner.assertOpen();
    const actualDigest = await owner.run(async () =>
      Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)), (value) =>
        value.toString(16).padStart(2, "0"),
      ).join(""),
    );
    owner.assertOpen();
    if (actualDigest !== digest) {
      throw new RealmError("contract_mismatch", `the module ${path} has the digest ${actualDigest}, not ${digest}`);
    }
    const blob = await importsBlobModules();
    owner.assertOpen();
    evaluation = evaluated();
    if (!evaluation) {
      const url = moduleURL(bytes, blob);
      const imported = import(/* @vite-ignore */ url) as Promise<Record<string, unknown>>;
      const promise = blob ? imported.finally(() => URL.revokeObjectURL(url)) : imported;
      // A new Blob URL for the same bytes evaluates them again, so a failure stays here too.
      evaluation = { promise, leases: 0, retired: false };
      this.#evaluated.set(digest, evaluation);
    }
    this.#releases.set(installation, release);
    evaluation.leases++;
    let exports: Record<string, unknown>;
    try {
      // An import cannot be cancelled.
      exports = await observePromise(evaluation.promise, owner.signal);
    } catch (cause) {
      owner.signal.throwIfAborted();
      throw reload(`its evaluation failed: ${String(cause)}`, cause);
    }
    owner.assertOpen();
    return exports;
  }

  async load(plan: LocalPlan, owner: Lifetime): Promise<Unit> {
    const exports = await this.evaluate(plan, owner);
    const definition = exports.default as Partial<Unit> | null | undefined;
    if (typeof definition?.setup !== "function") {
      throw new RealmError(
        "contract_mismatch",
        `the default export of the module ${plan.unit.module.path} is not a unit`,
      );
    }
    return definition as Unit;
  }
}
