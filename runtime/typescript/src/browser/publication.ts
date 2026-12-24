import type { Contribution, Point } from "@frame/sdk";
import { canonicalJSON } from "@frame/sdk/json";
import type { PublicationRequest } from "../protocol.generated.js";
import type { Commands } from "./command.js";
import { askHost, type ControlChannel } from "./control.js";
import type { ObjectRef, RealmObjects } from "./objects.js";
import { onRelease, whileOpen, type RealmScope } from "./scope.js";

export interface Publication {
  readonly object: ObjectRef;
  /**
   * If the Host refuses, the object ends. After any other failure the caller can
   * publish again or withdraw.
   */
  publish(): Promise<void>;
  /** Permanent. A Use that already borrows the object keeps it. */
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
  const lifetime = execution.lifetime.branch(`publication ${name}`);
  const object = objects.provide(name, point.ref, value, lifetime);
  const member = {
    executionId: execution.name.executionId,
    export: { name, contract: point.ref },
    objectId: object.objectId,
    metadataJson,
  };
  const open = whileOpen(lifetime, { commands, host });
  // Set as soon as the Host may know of the member.
  let request: PublicationRequest | undefined;
  return Object.freeze({
    object,
    publish: async () => {
      const { commands, host } = open();
      host.assertConnected();
      if (!request) {
        const command = commands.take();
        onRelease(lifetime, () => commands.release(command));
        request = { command, ...member };
      }
      await askHost(lifetime, host.channel, "publish", request);
    },
    withdraw: async () => {
      if (lifetime.closing) return;
      if (request) await open().host.channel.request("withdraw", request.command);
      lifetime.beginClose();
    },
  });
}
