import type { CloseOutcome, ConverterUpdateView } from "./api.generated.ts";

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

export function converterUpdateDetails(update: ConverterUpdateView): string[] {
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
  for (const instance of diagnostics.instances ?? []) {
    details.push(
      `Instance ${instance.id} · ${instance.source.installationId}/${instance.source.unitId} · ${instance.state}`,
    );
    if (instance.consumerInstances?.length)
      details.push(
        `Consumers holding ${instance.id} · ${instance.consumerInstances.join(", ")}`,
      );
    if (instance.uses?.length)
      details.push(`Uses holding ${instance.id} · ${instance.uses.join(", ")}`);
    if (instance.close)
      details.push(...closeDetails(`Instance ${instance.id}`, instance.close));
    if (instance.failure) details.push(instance.failure);
  }
  for (const instance of update.originalInstances ?? [])
    details.push(
      update.retiredInstances?.includes(instance)
        ? `Retired original instance ${instance}`
        : `Awaiting retirement of original instance ${instance}`,
    );
  for (const execution of diagnostics.executions ?? []) {
    details.push(`Execution ${execution.id} · SQLite ${execution.state}`);
    for (const proof of execution.recordedProofs ?? [])
      details.push(`Recorded ${proof.scope} proof ${proof.id}`);
    details.push(
      execution.exit
        ? `Execution exit ${execution.exit.id} · ${execution.exit.kind}`
        : `Execution ${execution.id} · awaiting exit confirmation`,
    );
  }
  for (const use of diagnostics.uses ?? []) {
    const subject = `Use ${use.id}`;
    if (use.host?.close) details.push(...closeDetails(subject, use.host.close));
    else if (use.host) details.push(`${subject} · held by Host`);
    if (use.host?.settlementError)
      details.push(
        `${subject} · settlement error · ${use.host.settlementError}`,
      );
    const protection = use.protection;
    if (!protection) continue;
    if (protection.hostRelease)
      details.push(
        `${subject} · settlement recorded for Host close ${protection.hostRelease.closeId}`,
      );
    else if (protection.realmExit)
      details.push(
        `${subject} · settlement recorded for Realm exit ${protection.realmExit.id}`,
      );
    else details.push(`${subject} · durable settlement pending`);
  }
  if (update.readiness) {
    details.push(
      `Readiness confirmed by conversion of ${update.readiness.source.path} · ${update.readiness.title || "Untitled"}`,
    );
    for (const issue of update.readiness.diagnostics)
      details.push(`${issue.rule} · ${issue.message}`);
  }
  if (update.failure) details.push(update.failure);
  for (const issue of diagnostics.errors ?? [])
    details.push(
      `Observation unavailable for ${issue.source} · ${issue.detail}`,
    );
  return details;
}
