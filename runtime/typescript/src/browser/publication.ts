import type { Contribution, Point } from "@frame/sdk";
import { canonicalJSON } from "@frame/sdk/json";
import type { PublicationRequest } from "../protocol.generated.js";
import type { Commands } from "./command.js";
import { askHost, type ControlChannel } from "./control.js";
import type { ObjectRef, RealmObjects } from "./objects.js";
import { onRelease, whileOpen, type RealmScope } from "./scope.js";

/** One member that a running execution adds to a Point its Unit declares. */
export interface Publication {
  readonly object: ObjectRef;
  /** Settles once the Host has answered. A refusal ends the object; any other failure can be published again. */
  publish(): Promise<void>;
  /** Takes the member off its Point for good. A Use that already borrows the object keeps it. */
  withdraw(): Promise<void>;
}

export function openPublication<M, V>(
  execution: RealmScope,
  point: Point<M, V>,
  name: string,
  { metadata, value }: Contribution<M, V>,
  objects: RealmObjects,
  commands: Commands,
  host: { readonly channel: ControlChannel; assertConnected(): void },
): Publication {
  const metadataJson = canonicalJSON(metadata);
  const command = commands.take();
  const lifetime = execution.lifetime.branch(`publication:${name}`);
  // By then the Host has refused or withdrawn it, or the exit of the execution covers it.
  onRelease(lifetime, () => commands.release(command));
  const object = objects.provide(name, point.ref, value, lifetime);
  const request: PublicationRequest = {
    command,
    executionId: execution.name.executionId,
    export: { name, contract: point.ref },
    objectId: object.objectId,
    metadataJson,
  };
  const open = whileOpen(lifetime, host);
  return Object.freeze({
    object,
    publish: async () => {
      const host = open();
      host.assertConnected();
      await askHost(lifetime, host.channel, "publish", request);
    },
    withdraw: async () => {
      if (lifetime.closing) return;
      await open().channel.request("withdraw", command);
      lifetime.beginClose();
    },
  });
}
