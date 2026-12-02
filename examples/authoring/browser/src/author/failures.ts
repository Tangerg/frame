export interface ConnectionFailure {
  readonly name: string;
  readonly message: string;
}

const maximumFailures = 32;
const maximumFailureTextLength = 512;

function failureText(text: string): string {
  // Copy through bounded bytes so a sliced string cannot retain its original large allocation.
  const bytes = new TextEncoder().encode(
    text.slice(0, maximumFailureTextLength),
  );
  return new TextDecoder().decode(bytes);
}

export class ConnectionFailures {
  readonly #records: ConnectionFailure[] = [];
  #omitted = 0;

  report(error: unknown, observeError?: (error: unknown) => unknown): void {
    this.record(error);
    if (observeError === undefined) return;
    try {
      const observation = observeError(error);
      if (observation !== undefined)
        void Promise.resolve(observation).catch((failure: unknown) => {
          this.record(failure);
        });
    } catch (failure) {
      // Diagnostics observers have no authority to stop connection recovery.
      this.record(failure);
    }
  }

  record(error: unknown): void {
    const record: ConnectionFailure =
      error instanceof Error
        ? { name: failureText(error.name), message: failureText(error.message) }
        : {
            name: "ThrownValue",
            message: "the operation threw a value without readable diagnostics",
          };
    if (this.#records.length === maximumFailures) {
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
