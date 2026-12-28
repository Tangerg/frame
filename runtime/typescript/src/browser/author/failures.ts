import { observeCallback } from "@frame/sdk";

export interface ConnectionFailure {
  readonly name: string;
  readonly message: string;
}

const MAX_FAILURES = 32;
const MAX_FAILURE_TEXT_LENGTH = 512;

function failureText(text: string): string {
  // In V8 a slice keeps the whole original string alive.
  const bytes = new TextEncoder().encode(text.slice(0, MAX_FAILURE_TEXT_LENGTH));
  return new TextDecoder().decode(bytes);
}

export class ConnectionFailures {
  readonly #records: ConnectionFailure[] = [];
  #omitted = 0;

  report(error: unknown, observeError?: (error: unknown) => unknown): void {
    this.record(error);
    if (observeError) observeCallback(observeError, error, (failure) => this.record(failure));
  }

  record(error: unknown): void {
    const record: ConnectionFailure =
      error instanceof Error
        ? { name: failureText(error.name), message: failureText(error.message) }
        : { name: "ThrownValue", message: `a thrown ${typeof error}` };
    if (this.#records.length === MAX_FAILURES) {
      this.#records.shift();
      this.#omitted++;
    }
    this.#records.push(Object.freeze(record));
  }

  get records(): readonly ConnectionFailure[] {
    return Object.freeze([...this.#records]);
  }

  get omitted(): number {
    return this.#omitted;
  }
}
