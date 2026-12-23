import { RealmError } from "./error.js";
import { captureProtocol } from "../protocol-capture.js";
import type { CloseProof, ProofAcknowledgement } from "../protocol.generated.js";
import type { ControlChannel } from "./control.js";
import { sameAuthority } from "./identity.js";

const SUPERSEDED_DELIVERY = Object.freeze(new RealmError("outcome_unknown", "proof delivery attempt was superseded"));

class ProofDelivery {
  readonly completion = Promise.withResolvers<void>();
  readonly replacement = Promise.withResolvers<{ work: Promise<void> }>();
  readonly stopping = new AbortController();

  constructor(readonly channel: ControlChannel) {}

  supersede(next: ProofDelivery): void {
    this.replacement.resolve({ work: next.completion.promise });
    this.stopping.abort(SUPERSEDED_DELIVERY);
  }
}

/** The right to prove one scope's exit. Recording and cancelling both use it up. */
export interface ProofReservation {
  record(proof: CloseProof): void;
  /** Only for an uncreated resource or one covered by its owning execution proof. */
  cancel(): void;
}

interface PendingProof {
  readonly acknowledged: PromiseWithResolvers<void>;
  readonly settled: () => void;
}

/** Realm bootstrap owns delivery; proof delivery is outside plugin Lifetimes. */
export class ProofOutbox {
  readonly recorded = new EventTarget();
  readonly #capacity: number;
  readonly #reserved = new Set<ProofReservation>();
  // Delivery follows evidence creation, not the earlier capacity reservation.
  readonly #pending = new Map<CloseProof, PendingProof>();
  #delivery?: ProofDelivery;

  constructor(capacity: number) {
    if (!Number.isSafeInteger(capacity) || capacity < 1)
      throw new TypeError("proof capacity must be a positive safe integer");
    this.#capacity = capacity;
  }

  /** The scope's owner learns through settled that it owes the Host nothing more. */
  reserve(settled: () => void = () => {}): ProofReservation {
    if (this.#reserved.size + this.#pending.size >= this.#capacity)
      throw new RealmError("capacity", "unacknowledged proof capacity reached");
    const reservation: ProofReservation = Object.freeze({
      record: (proof: CloseProof) => {
        this.#reserved.delete(reservation);
        this.#pending.set(captureProtocol("CloseProof", proof), {
          acknowledged: Promise.withResolvers<void>(),
          settled,
        });
        this.recorded.dispatchEvent(new Event("recorded"));
      },
      cancel: () => {
        this.#reserved.delete(reservation);
        settled();
      },
    });
    this.#reserved.add(reservation);
    return reservation;
  }

  get pending(): readonly CloseProof[] {
    return Object.freeze([...this.#pending.keys()]);
  }
  get empty(): boolean {
    return this.#reserved.size + this.#pending.size === 0;
  }

  flush(channel: ControlChannel): Promise<void> {
    if (this.#delivery?.channel === channel) return this.#delivery.completion.promise;
    const previous = this.#delivery;
    const delivery = new ProofDelivery(channel);
    this.#delivery = delivery;
    previous?.supersede(delivery);
    void this.#deliver(delivery);
    return delivery.completion.promise;
  }

  async #deliver(delivery: ProofDelivery): Promise<void> {
    try {
      // An acknowledged proof leaves the map and one recorded during a send joins
      // its end, so this iteration finishes only when nothing is pending.
      for (const [proof, { acknowledged }] of this.#pending) {
        const sent = this.#send(delivery, proof);
        const result = await Promise.race([sent, acknowledged.promise, delivery.replacement.promise]);
        if (result || this.#delivery !== delivery) {
          const replacement = result ?? (await delivery.replacement.promise);
          await replacement.work;
          break;
        }
      }
      // Complete a current delivery in the same turn as its last ready check;
      // a new proof must never join a drain that already decided it had no work.
      if (this.#delivery === delivery) this.#delivery = undefined;
      delivery.completion.resolve();
    } catch (error) {
      if (this.#delivery === delivery) this.#delivery = undefined;
      delivery.completion.reject(error);
    }
  }

  async #send(delivery: ProofDelivery, proof: CloseProof): Promise<void> {
    const { channel } = delivery;
    let ack: ProofAcknowledgement;
    try {
      ack = await channel.control.prove(proof, delivery.stopping.signal);
    } catch (error) {
      if (!this.#pending.has(proof)) return;
      throw error;
    }
    const entry = this.#pending.get(proof);
    if (!entry) return;
    if (ack.closeId !== proof.closeId || !sameAuthority(ack.authority, channel.authority) || !ack.recorded)
      throw new RealmError("outcome_unknown", "host has not durably acknowledged this exit proof");
    // A retired transport can still confirm this exact evidence. It cannot
    // remove another attempt or repeat the acknowledgement transition.
    this.#pending.delete(proof);
    entry.acknowledged.resolve();
    entry.settled();
  }
}
