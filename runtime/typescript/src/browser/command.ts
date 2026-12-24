import { captureProtocol } from "../protocol-capture.js";
import type { CommandID } from "../protocol.generated.js";
import { RealmError } from "./error.js";

export class Commands {
  readonly #idle: CommandID[] = [];
  #slots = 0;

  take(): CommandID {
    const { slot, turn } = this.#idle.pop() ?? { slot: this.#slots++, turn: 0 };
    try {
      return captureProtocol("CommandID", { slot, turn: turn + 1 });
    } catch (cause) {
      throw new RealmError("capacity", "every command of this page is in use; withdraw a publication first", { cause });
    }
  }

  release(command: CommandID): void {
    this.#idle.push(command);
  }
}
