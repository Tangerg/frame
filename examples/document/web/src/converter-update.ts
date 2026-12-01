import type { ConverterUpdateView } from "./api.generated.ts";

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
    if (instance.close) {
      details.push(
        `Close ${instance.close.id} · ${instance.close.activeWork} active Work`,
      );
      if (instance.close.pending.length)
        details.push(`Awaiting release · ${instance.close.pending.join(", ")}`);
      for (const failure of instance.close.failures)
        details.push(`Cleanup ${failure.resource} · ${failure.detail}`);
    }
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
    if (use.hostRelease)
      details.push(
        `Use ${use.id} · settled with Host close ${use.hostRelease.closeId}`,
      );
    else if (use.realmExit)
      details.push(
        `Use ${use.id} · settled with Realm exit ${use.realmExit.id}`,
      );
    else details.push(`Use ${use.id} · settlement pending`);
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
