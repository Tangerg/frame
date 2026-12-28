import type {
  CloseOutcome,
  ConverterReadiness,
  ConverterUpdateView,
  Execution,
  Instance,
  Use,
} from "./api.generated.ts";

function closeDetails(subject: string, close: CloseOutcome): string[] {
  const status = close.released ? "released" : `${close.activeWork} Work still running`;
  const details = [`${subject} · close ${close.id} · ${status}`];
  if (close.pending.length) details.push(`Not released yet · ${close.pending.join(", ")}`);
  for (const failure of close.failures) {
    details.push(`Cleanup failed · ${failure.resource} · ${failure.detail}`);
  }
  return details;
}

function dependencyDetails(update: ConverterUpdateView): string[] {
  const { expectedRelease, retainedConflict, retained, useConflict, importFailure } = update.diagnostics;
  const details = [`Status at ${update.observedAt}`, `New release ${update.release}`];
  if (expectedRelease) details.push(`Old release ${expectedRelease}`);
  if (retainedConflict) {
    details.push(`Refused because ${retainedConflict.ownerId} needed release ${retainedConflict.dependency.release}`);
  }
  if (useConflict) {
    details.push(`Refused because Use ${useConflict.id} needed release ${useConflict.dependency.release}`);
  }
  for (const { ownerId, dependency } of retained ?? []) {
    details.push(`${ownerId} needs release ${dependency.release}`);
  }
  for (const task of update.blockingTasks ?? []) {
    const run = task.runStatus ? ` · ${task.runStatus.replaceAll("_", " ")}` : "";
    details.push(`Blocking task ${task.id} · ${task.state}${run} · needs release ${task.dependency.release}`);
  }
  for (const task of update.taskSettlements ?? []) {
    details.push(`Task ${task.id} has ended · ${task.state}`);
  }
  if (importFailure) {
    const { consumer, import: slot } = importFailure;
    details.push(`Unable to bind import ${slot.slot} of ${consumer.installationId}/${consumer.unitId}`);
  }
  return details;
}

function instanceDetails(instance: Instance): string[] {
  const details = [
    `Instance ${instance.id} · ${instance.source.installationId}/${instance.source.unitId} · ${instance.state}`,
  ];
  if (instance.consumerInstances?.length) {
    details.push(`Consumers of ${instance.id} · ${instance.consumerInstances.join(", ")}`);
  }
  if (instance.uses?.length) details.push(`Uses of ${instance.id} · ${instance.uses.join(", ")}`);
  if (instance.close) details.push(...closeDetails(`Instance ${instance.id}`, instance.close));
  if (instance.failure) details.push(instance.failure);
  return details;
}

function executionDetail({ id, exitKind }: Execution): string {
  return exitKind ? `Execution ${id} has ended` : `Execution ${id} is not known to have ended`;
}

function useDetails({ id, host, protection }: Use): string[] {
  const subject = `Use ${id}`;
  const details: string[] = [];
  if (host?.close) {
    details.push(...closeDetails(subject, host.close));
  } else if (host) {
    details.push(`${subject} · open`);
  }
  if (host?.settlementError) details.push(`${subject} · end not stored · ${host.settlementError}`);
  if (!protection) return details;
  if (protection.hostRelease) {
    details.push(`${subject} · end stored · close ${protection.hostRelease.closeId}`);
  } else if (protection.realmExitKind) {
    details.push(`${subject} · end stored · confirmed by the page`);
  } else {
    details.push(`${subject} · end not stored yet`);
  }
  return details;
}

function readinessDetails(readiness: ConverterReadiness): string[] {
  return [
    `Test conversion of ${readiness.source.path} succeeded · ${readiness.title || "Untitled"}`,
    ...readiness.diagnostics.map((issue) => `${issue.rule} · ${issue.message}`),
  ];
}

export function converterUpdateDetails(update: ConverterUpdateView): string[] {
  const diagnostics = update.diagnostics;
  return [
    ...dependencyDetails(update),
    ...(diagnostics.instances ?? []).flatMap(instanceDetails),
    ...(update.originalInstances ?? []).map((instance) =>
      update.retiredInstances?.includes(instance)
        ? `Old instance ${instance} has ended`
        : `Old instance ${instance} is ending`,
    ),
    ...(diagnostics.executions ?? []).map(executionDetail),
    ...(diagnostics.uses ?? []).flatMap(useDetails),
    ...(update.readiness ? readinessDetails(update.readiness) : []),
    ...(update.failure ? [update.failure] : []),
    ...(diagnostics.errors ?? []).map((issue) => `Unable to read ${issue.source} · ${issue.detail}`),
  ];
}
