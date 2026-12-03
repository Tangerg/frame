import type {
  CloseOutcome,
  ConverterReadiness,
  ConverterUpdateView,
  Execution,
  Instance,
  Use,
} from "./api.generated.ts";

function closeDetails(subject: string, close: CloseOutcome): string[] {
  const status = close.released
    ? "resources released"
    : `${close.activeWork} active Work`;
  const details = [`${subject} · close ${close.id} · ${status}`];
  if (close.pending.length)
    details.push(`Awaiting release · ${close.pending.join(", ")}`);
  for (const failure of close.failures)
    details.push(`Cleanup ${failure.resource} · ${failure.detail}`);
  return details;
}

function dependencyDetails(update: ConverterUpdateView): string[] {
  const diagnostics = update.diagnostics;
  const details = [
    `Observed at ${update.observedAt}`,
    `Target release ${update.release}`,
  ];
  if (diagnostics.expectedRelease)
    details.push(`Original release ${diagnostics.expectedRelease}`);
  if (diagnostics.retainedConflict)
    details.push(
      `Original refusal from business owner ${diagnostics.retainedConflict.ownerId} for release ${diagnostics.retainedConflict.dependency.release}`,
    );
  for (const retention of diagnostics.retained ?? [])
    details.push(
      `Current durable holder ${retention.ownerId} · retains ${retention.dependency.release}`,
    );
  for (const task of update.blockingTasks ?? []) {
    const run = task.runStatus
      ? ` · ${task.runStatus.replaceAll("_", " ")}`
      : "";
    details.push(
      `Blocking task ${task.id} · ${task.state}${run} · retains ${task.dependency.release}`,
    );
  }
  for (const task of update.taskSettlements ?? [])
    details.push(`Original task ${task.id} settled · ${task.state}`);
  if (diagnostics.useConflict)
    details.push(
      `Original refusal from Use ${diagnostics.useConflict.id} for release ${diagnostics.useConflict.dependency.release}`,
    );
  if (diagnostics.importFailure) {
    const { consumer, import: slot } = diagnostics.importFailure;
    details.push(
      `Binding refused for ${consumer.installationId}/${consumer.unitId} · slot ${slot.slot}`,
    );
  }
  return details;
}

function instanceDetails(instance: Instance): string[] {
  const details = [
    `Instance ${instance.id} · ${instance.source.installationId}/${instance.source.unitId} · ${instance.state}`,
  ];
  if (instance.consumerInstances?.length)
    details.push(
      `Consumers holding ${instance.id} · ${instance.consumerInstances.join(", ")}`,
    );
  if (instance.uses?.length)
    details.push(`Uses holding ${instance.id} · ${instance.uses.join(", ")}`);
  if (instance.close)
    details.push(...closeDetails(`Instance ${instance.id}`, instance.close));
  if (instance.failure) details.push(instance.failure);
  return details;
}

function executionDetails(execution: Execution): string[] {
  return [
    `Execution ${execution.id} · SQLite ${execution.state}`,
    ...(execution.recordedProofs ?? []).map(
      (proof) => `Recorded ${proof.scope} proof ${proof.id}`,
    ),
    execution.exit
      ? `Execution exit ${execution.exit.id} · ${execution.exit.kind}`
      : `Execution ${execution.id} · awaiting exit confirmation`,
  ];
}

function useDetails(use: Use): string[] {
  const subject = `Use ${use.id}`;
  const details: string[] = [];
  if (use.host?.close) details.push(...closeDetails(subject, use.host.close));
  else if (use.host) details.push(`${subject} · held by Host`);
  if (use.host?.settlementError)
    details.push(`${subject} · settlement error · ${use.host.settlementError}`);
  const protection = use.protection;
  if (!protection) return details;
  if (protection.hostRelease)
    details.push(
      `${subject} · settlement recorded for Host close ${protection.hostRelease.closeId}`,
    );
  else if (protection.realmExit)
    details.push(
      `${subject} · settlement recorded for Realm exit ${protection.realmExit.id}`,
    );
  else details.push(`${subject} · durable settlement pending`);
  return details;
}

function readinessDetails(readiness: ConverterReadiness): string[] {
  return [
    `Readiness confirmed by conversion of ${readiness.source.path} · ${readiness.title || "Untitled"}`,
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
        ? `Retired original instance ${instance}`
        : `Awaiting retirement of original instance ${instance}`,
    ),
    ...(diagnostics.executions ?? []).flatMap(executionDetails),
    ...(diagnostics.uses ?? []).flatMap(useDetails),
    ...(update.readiness ? readinessDetails(update.readiness) : []),
    ...(update.failure ? [update.failure] : []),
    ...(diagnostics.errors ?? []).map(
      (issue) =>
        `Observation unavailable for ${issue.source} · ${issue.detail}`,
    ),
  ];
}
