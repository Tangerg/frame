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
  {
    name: "thenable rejection",
    fail(error: Error): unknown {
      return new Proxy(
        {},
        {
          get(_target, key) {
            if (key !== "then") return undefined;
            return (_resolve: unknown, reject: (error: unknown) => void) => {
              reject(error);
              reject(new Error("duplicate settlement"));
              throw new Error("throw after settlement");
            };
          },
        },
      );
    },
  },
  {
    name: "throwing then getter",
    fail(error: Error): unknown {
      return new Proxy(
        {},
        {
          get() {
            throw error;
          },
        },
      );
    },
  },
];
