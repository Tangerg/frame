import { contractText, RealmError } from "./error.js";
import { captureProtocol } from "../protocol-capture.js";
import { Point, sameContract } from "@frame/sdk";
import { parseJSON } from "@frame/sdk/json";
import type { Candidate, Selection, Snapshot } from "../protocol.generated.js";

export interface Choice<M> {
  readonly candidate: Candidate;
  readonly metadata: M;
}

function freezeGraph<T>(value: T): T {
  const visited = new Set<object>();
  const freeze = (node: unknown): void => {
    if (node === null || typeof node !== "object" || visited.has(node)) return;
    visited.add(node);
    Object.freeze(node);
    for (const child of Object.values(node)) {
      freeze(child);
    }
  };
  freeze(value);
  return value;
}

/**
 * The selection keeps the order that choose returns. It grants nothing until the
 * Host admits it.
 */
export function select<M, V>(
  snapshot: Snapshot,
  point: Point<M, V>,
  rule: string,
  choose: (choices: readonly Choice<M>[]) => readonly Choice<M>[],
  decode: (value: unknown) => M,
): Selection {
  const captured = captureProtocol("Snapshot", snapshot);
  if (!captured.reads.some((read) => sameContract(read.point, point.ref))) {
    throw new RealmError("contract_mismatch", `the snapshot does not contain the point ${contractText(point.ref)}`);
  }
  if (!rule) throw new TypeError("the selection rule needs a name");
  const choices = Object.freeze(
    captured.candidates
      .filter((candidate) => sameContract(candidate.source.contract, point.ref))
      .map((candidate) =>
        Object.freeze({ candidate, metadata: freezeGraph(decode(parseJSON(candidate.metadataJson))) }),
      ),
  );
  const publicationIds: string[] = [];
  const seen = new Set<Choice<M>>();
  for (const entry of choose(choices)) {
    if (!choices.includes(entry) || seen.has(entry)) {
      throw new RealmError("stale_binding", `the rule ${rule} chose a member twice or one that it did not receive`);
    }
    seen.add(entry);
    publicationIds.push(entry.candidate.publicationId);
  }
  return Object.freeze({ point: point.ref, rule, publicationIds: Object.freeze(publicationIds) });
}
