import { captureProtocol } from "../protocol-capture.js";
import type { CommandID } from "../protocol.generated.js";

/**
 * Names what this Runtime asks its Host to create. A slot serves one command at a
 * time, and its next turn has the Host refuse every late copy of the last one.
 */
export class Commands {
  readonly #idle: CommandID[] = [];
  #slots = 0;

  /** Throws while every slot that the protocol can name is in use. */
  take(): CommandID {
    const { slot, turn } = this.#idle.pop() ?? { slot: this.#slots++, turn: 0 };
    return captureProtocol("CommandID", { slot, turn: turn + 1 });
  }

  /** Frees the slot of a command that this Runtime will neither repeat nor withdraw. Called once for each. */
  release(command: CommandID): void {
    this.#idle.push(command);
  }
}
