export async function readResponseBytes(response: Response, maximumBytes: number): Promise<Uint8Array<ArrayBuffer>> {
  if (!Number.isSafeInteger(maximumBytes) || maximumBytes < 0) {
    throw new TypeError("the byte limit of a response must be zero or a positive integer");
  }
  if (!response.body) throw new Error("the response has no body");
  const reader = response.body.getReader();
  let bytes = new Uint8Array(0);
  let length = 0;
  try {
    for (;;) {
      const next = await reader.read();
      if (next.done) return bytes.subarray(0, length);
      const required = length + next.value.byteLength;
      if (required > maximumBytes) throw new Error(`the response has more than ${maximumBytes} bytes`);
      if (required > bytes.length) {
        const expanded = new Uint8Array(Math.min(maximumBytes, Math.max(required, 2 * bytes.length)));
        expanded.set(bytes);
        bytes = expanded;
      }
      bytes.set(next.value, length);
      length = required;
    }
  } catch (error) {
    try {
      await reader.cancel(error);
    } catch (cleanup) {
      throw new AggregateError([error, cleanup], "the response could not be read, and its body could not be cancelled");
    }
    throw error;
  } finally {
    reader.releaseLock();
  }
}
