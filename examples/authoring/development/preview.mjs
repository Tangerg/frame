export function previewSession(client, reference) {
  async function query() {
    const task = client.createConversion(reference);
    try {
      const converted = await task.run();
      return await converted.with(({ document, diagnostics }) => ({
        document,
        diagnostics,
      }));
    } finally {
      await task.close();
    }
  }

  return {
    async prepare() {
      await client.activate("converter");
      await client.activate("validator");
      return await query();
    },
    query,
    close: () => client.close(),
  };
}
