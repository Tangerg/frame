export const callbackFailures = [
  {
    name: "synchronous exception",
    fail(error: Error): unknown {
      throw error;
    },
  },
  {
    name: "async rejection",
    async fail(error: Error) {
      await Promise.resolve();
      throw error;
    },
  },
];
