import type { Lifetime } from "@frame/sdk";
import type { ExitScope } from "../protocol.generated.js";
import { askHost, type ControlChannel } from "./control.js";

export function onRelease(lifetime: Lifetime, released: () => void): void {
  lifetime.observeExit(({ status }) => {
    if (status === "released") released();
  });
}

export class RealmScope {
  readonly name: ExitScope;
  readonly lifetime: Lifetime;
  #admitted = false;

  constructor(name: ExitScope, lifetime: Lifetime) {
    this.name = name;
    this.lifetime = lifetime;
  }

  get unanswered(): boolean {
    return !this.#admitted && !this.lifetime.closing;
  }

  get serves(): boolean {
    return this.#admitted && !this.lifetime.closing;
  }

  async admit(channel: ControlChannel): Promise<void> {
    if (this.#admitted) return;
    await askHost(this.lifetime, channel, "admit", this.name);
    this.#admitted = true;
  }
}

export function whileOpen<T>(lifetime: Lifetime, value: T): () => T {
  let held: { readonly value: T } | undefined = { value };
  onRelease(lifetime, () => {
    held = undefined;
  });
  return () => {
    lifetime.assertOpen();
    return held!.value;
  };
}
