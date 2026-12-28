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

async function sha256(bytes: Uint8Array<ArrayBuffer>): Promise<string> {
  const hash = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  return Array.from(hash, (value) => value.toString(16).padStart(2, "0")).join("");
}

function reloadRequired(path: string, reason: string, cause?: unknown): RealmError {
  return new RealmError("reload_required", `load the page again to run the module ${path}: ${reason}`, { cause });
}

/** What one owner holds of a module: the lease of its bytes and a share of its evaluation. */
class LeasedModule {
  readonly #owner: Lifetime;
  readonly #cleanup: Cleanup;
  #lease: Pick<ModuleLease, "close"> | undefined;
  #evaluation: Evaluation | undefined;

  constructor(owner: Lifetime, path: string) {
    this.#owner = owner;
    this.#cleanup = owner.cleanup(() => this.#close(), `module ${path}`);
  }

  read(open: (signal: AbortSignal) => Promise<ModuleLease>): Promise<Uint8Array<ArrayBuffer>> {
    return this.#owner.run(async (signal) => {
      const opened = await open(signal);
      this.#lease = opened;
      const lease = { close: opened.close.bind(opened) };
      this.#lease = lease;
      const bytes = new Uint8Array(opened.bytes);
      const closed = opened.closed;
      if (closed) {
        const ended = () => {
          if (this.#lease === lease) this.#owner.beginClose();
        };
        void closed.then(ended, ended);
      }
      return bytes;
    });
  }

  share(evaluation: Evaluation): void {
    this.#evaluation = evaluation;
    evaluation.leases++;
  }

  async #close(): Promise<void | Release> {
    if (!this.#lease) return;
    const result = await this.#lease.close({
      confirmReleased: (evidence) => {
        this.#cleanup.confirmReleased(evidence);
        this.#retire();
      },
    });
    if (result === undefined || result.status === "released") this.#retire();
    return result;
  }

  #retire(): void {
    if (!this.#lease) return;
    this.#lease = undefined;
    if (!this.#evaluation) return;
    this.#evaluation.leases--;
    if (this.#evaluation.leases === 0) this.#evaluation.retired = true;
  }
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
    const { path, digest } = unit.module;
    this.#existing(unit);
    const leased = new LeasedModule(owner, path);
    const bytes = await leased.read((signal) => this.#open(unit, signal));
    owner.assertOpen();
    const actualDigest = await owner.run(() => sha256(bytes));
    owner.assertOpen();
    if (actualDigest !== digest) {
      throw new RealmError("contract_mismatch", `the module ${path} has the digest ${actualDigest}, not ${digest}`);
    }
    const blob = await importsBlobModules();
    owner.assertOpen();
    const evaluation = this.#existing(unit) ?? this.#start(digest, moduleURL(bytes, blob), blob);
    this.#releases.set(unit.source.installationId, unit.source.release);
    leased.share(evaluation);
    let exports: Record<string, unknown>;
    try {
      // An import cannot be cancelled.
      exports = await observePromise(evaluation.promise, owner.signal);
    } catch (cause) {
      owner.signal.throwIfAborted();
      throw reloadRequired(path, `its evaluation failed: ${String(cause)}`, cause);
    }
    owner.assertOpen();
    return exports;
  }

  /** Throws if only another page can run the module. */
  #existing({ source, module }: PlannedUnit): Evaluation | undefined {
    const { installationId: installation, release } = source;
    const running = this.#releases.get(installation) ?? release;
    if (running !== release) {
      throw reloadRequired(module.path, `the page has already run release ${running} of ${installation}`);
    }
    const evaluation = this.#evaluated.get(module.digest);
    if (evaluation?.retired) throw reloadRequired(module.path, "nothing in the page uses it any more");
    return evaluation;
  }

  #start(digest: string, url: string, blob: boolean): Evaluation {
    const imported = import(/* @vite-ignore */ url) as Promise<Record<string, unknown>>;
    const promise = blob ? imported.finally(() => URL.revokeObjectURL(url)) : imported;
    // A new Blob URL for the same bytes evaluates them again, so a failure stays here too.
    const evaluation = { promise, leases: 0, retired: false };
    this.#evaluated.set(digest, evaluation);
    return evaluation;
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
