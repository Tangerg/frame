/** Callers join one attempt at a time. The first that succeeds answers every later call. */
export function retryable<T>(work: () => Promise<T>): () => Promise<T> {
  let attempt: Promise<T> | undefined;
  return () => {
    if (attempt) return attempt;
    // Work that closes something can call back, so the attempt is known before it starts.
    const { promise, resolve } = Promise.withResolvers<T>();
    attempt = promise.catch((error) => {
      attempt = undefined;
      throw error;
    });
    resolve(work());
    return attempt;
  };
}
