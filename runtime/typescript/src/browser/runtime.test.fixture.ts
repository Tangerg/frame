import { setImmediate } from "node:timers/promises";
import { vi } from "vitest";
import { defineUnit, Point, Service, type ContractRef, type Unit } from "@frame/sdk";
import type {
  AcquiredUse,
  CommandID,
  ControlInputs,
  ControlOutputs,
  ExitScope,
  LocalPlan,
  PlannedUnit,
  Poll,
  ReadyReport,
} from "../protocol.generated.js";
import type { HostControl } from "./control.js";
import { Runtime, type RuntimeOptions } from "./runtime.js";

export const digest = "a".repeat(64);
export const idle: Poll = { realm: "window", revision: "0", sealed: false, plans: [], fences: [] };

export const ref = (name: string, kind: ContractRef["kind"] = "service"): ContractRef => ({
  name,
  version: "1",
  digest,
  kind,
  mode: "native",
});
export const files = new Service<{ read(): string }>(ref("documents.files"));
export const additions = new Point<{ title: string }, { value: string }>(ref("documents.additions", "point"));

export const reader = defineUnit({
  id: "reader",
  imports: {},
  exports: { files },
  setup: ({ configuration }) => ({ files: { read: () => configuration as string } }),
});

interface UnitPlan {
  readonly exports?: PlannedUnit["exports"];
  readonly imports?: PlannedUnit["imports"];
  readonly configuration?: unknown;
}

export function plan(
  executionId: string,
  unitId: string,
  { exports = [], imports = [], configuration = executionId }: UnitPlan = {},
): LocalPlan {
  return {
    executionId,
    unit: {
      source: { installationId: "installation", release: digest, unitId },
      configurationJson: JSON.stringify(configuration),
      module: { path: unitId, digest },
      imports,
      exports,
    },
  };
}

export function readerPlan(executionId: string): LocalPlan {
  return plan(executionId, "reader", { exports: [{ name: "files", contract: files.ref }] });
}

export type HostMethods = {
  [K in keyof ControlInputs]: (input: ControlInputs[K], signal?: AbortSignal) => Promise<ControlOutputs[K]>;
};

export function hostControl(methods: HostMethods): HostControl {
  return {
    request: <K extends keyof ControlInputs>(method: K, input: ControlInputs[K], signal?: AbortSignal) =>
      methods[method](input, signal),
    close: async () => {},
  };
}

export function aborted(signal: AbortSignal): Promise<never> {
  return new Promise((_resolve, reject) => {
    const abort = () => reject(signal.reason);
    if (signal.aborted) abort();
    else signal.addEventListener("abort", abort, { once: true });
  });
}

export function fixture(
  units: Readonly<Record<string, Unit>>,
  { proofCapacity = 128, ...adapters }: Partial<Omit<RuntimeOptions, "control">> = {},
) {
  const listed: { plans: LocalPlan[]; fences: ExitScope[] } = { plans: [], fences: [] };
  const reports: ReadyReport[] = [];
  const exits: ExitScope[] = [];
  const withdrawn: CommandID[] = [];
  const settle = (executionId: string) => {
    listed.plans = listed.plans.filter((plan) => plan.executionId !== executionId);
  };
  const host = {
    poll: vi.fn<HostMethods["poll"]>(async ({ after }, signal) =>
      after === undefined ? { ...idle, ...listed } : aborted(signal!),
    ),
    admit: vi.fn<HostMethods["admit"]>(async () => {}),
    ready: vi.fn<HostMethods["ready"]>(async (report) => {
      reports.push(report);
      settle(report.executionId);
    }),
    snapshot: vi.fn<HostMethods["snapshot"]>(async () => ({ reads: [], candidates: [] })),
    acquire: vi.fn<HostMethods["acquire"]>(async () => {
      throw new Error("the test has to select a Use");
    }),
    publish: vi.fn<HostMethods["publish"]>(async () => {}),
    withdraw: vi.fn<HostMethods["withdraw"]>(async (command) => void withdrawn.push(command)),
    prove: vi.fn<HostMethods["prove"]>(async (exit) => {
      exits.push(exit);
      if (exit.useId === undefined) settle(exit.executionId);
    }),
  };
  const control = hostControl(host);
  const runtime = new Runtime({
    control,
    proofCapacity,
    load: ({ unit }) => units[unit.module.path]!,
    remote() {
      throw new Error("the test has to provide remote values");
    },
    ...adapters,
  });
  const objects = (executionId: string) =>
    reports.find((report) => report.executionId === executionId)!.objects.map(({ objectId }) => objectId);
  let uses = 0;
  const acquired = (
    executionId: string,
    {
      id = `use:${++uses}`,
      owner = { executionId },
      objects: borrowed = objects(executionId),
    }: Partial<AcquiredUse> = {},
  ): AcquiredUse => ({ id, owner, objects: borrowed });
  return {
    runtime,
    host,
    control,
    listed,
    reports,
    exits,
    withdrawn,
    objects,
    acquired,
    use: (executionId: string, changes?: Partial<AcquiredUse>) =>
      runtime.acquireFrom(async () => acquired(executionId, changes)),
    async fence(...fences: ExitScope[]): Promise<void> {
      listed.fences = fences;
      await runtime.poll();
      await setImmediate();
    },
  };
}
