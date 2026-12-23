import type { Lifetime } from "@frame/sdk";
import type { ExitScope } from "../protocol.generated.js";
import { askHost, type ControlChannel } from "./control.js";

/** One execution or Use that this Runtime holds, whose exit it owes its Host. */
export class RealmScope {
  readonly name: ExitScope;
  readonly lifetime: Lifetime;
  #admitted = false;

  constructor(name: ExitScope, lifetime: Lifetime) {
    this.name = name;
    this.lifetime = lifetime;
  }

  /** Whether the Host has yet to say that this scope may start. */
  get unanswered(): boolean {
    return !this.#admitted && !this.lifetime.closing;
  }

  /** Nothing runs in a scope before the Host acknowledges that it awaits the exit. */
  async admit(channel: ControlChannel): Promise<void> {
    if (this.#admitted) return;
    await askHost(this.lifetime, channel, "admit", this.name);
    this.#admitted = true;
  }
}

/**
 * Reaches a value for as long as its scope accepts work. An application may keep
 * a handle long after that, which then retains nothing of the Realm.
 */
export function whileOpen<T>(lifetime: Lifetime, value: T): () => T {
  let held: { readonly value: T } | undefined = { value };
  lifetime.observeExit((outcome) => {
    if (outcome.status === "released") held = undefined;
  });
  return () => {
    lifetime.assertOpen();
    return held!.value;
  };
}
