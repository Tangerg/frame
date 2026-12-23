export function retryable<T>(work: () => Promise<T>): () => Promise<T> {
  let attempt: Promise<T> | undefined;
  return () => {
    if (attempt) return attempt;
    const { promise, resolve } = Promise.withResolvers<T>();
    attempt = promise.catch((error) => {
      attempt = undefined;
      throw error;
    });
    resolve(work());
    return attempt;
  };
}
