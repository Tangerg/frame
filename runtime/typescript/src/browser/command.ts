import { captureProtocol } from "../protocol-capture.js";
import type { CommandID } from "../protocol.generated.js";

export class Commands {
  readonly #idle: CommandID[] = [];
  #slots = 0;

  take(): CommandID {
    const { slot, turn } = this.#idle.pop() ?? { slot: this.#slots++, turn: 0 };
    return captureProtocol("CommandID", { slot, turn: turn + 1 });
  }

  release(command: CommandID): void {
    this.#idle.push(command);
  }
}
