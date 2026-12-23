import { RealmError } from "./error.js";
import type { Lifetime } from "@frame/sdk";
import type { DecisionResult, ReadyReport } from "../protocol.generated.js";
import { isControlRefusal, type ControlChannel } from "./control.js";

export class ReadySubmission {
  readonly #report: ReadyReport;
  readonly #lifetime: Lifetime;
  #dispatched = false;

  constructor(report: ReadyReport, lifetime: Lifetime) {
    this.#report = report;
    this.#lifetime = lifetime;
  }

  async submit(channel: ControlChannel): Promise<void> {
    const previouslyDispatched = this.#dispatched;
    let result: DecisionResult;
    try {
      result = await this.#lifetime.run(() => {
        this.#dispatched = true;
        return channel.observe((control, signal) => control.ready(this.#report, signal));
      });
    } catch (cause) {
      if (!previouslyDispatched && (!this.#dispatched || isControlRefusal(cause))) {
        await this.#lifetime.close();
        throw cause;
      }
      // An earlier Ready may have committed. A later refused call cannot release
      // prepared objects that exact Host Uses may already reference.
      throw new RealmError("outcome_unknown", "ready acknowledgement is unknown; prepared execution is retained", {
        cause,
      });
    }
    if (result.decision === "rejected") {
      await this.#lifetime.close();
      throw new RealmError("stale_binding", "host rejected the prepared execution");
    }
    if (result.decision !== "accepted")
      throw new RealmError("outcome_unknown", "prepared acknowledgement remains unknown");
  }
}
