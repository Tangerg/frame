import { chromium } from "playwright";

export async function openChromium(executablePath, clientURL, bootstrap) {
  const browser = await chromium.launch({ executablePath });
  try {
    const page = await browser.newPage();
    page.on("pageerror", (error) => console.error(String(error)));
    page.on("console", (message) => {
      if (message.type() === "error") console.error(message.text());
    });
    await page.goto(bootstrap.origin);
    await page.evaluate(
      async ({ bootstrap, clientURL }) => {
        const { openDevelopment } = await import(clientURL);
        globalThis.frameDevelopment = await openDevelopment(
          bootstrap,
          (error) => console.error(String(error)),
        );
      },
      { bootstrap, clientURL },
    );
    return {
      prepare: () => page.evaluate(() => globalThis.frameDevelopment.prepare()),
      query: () => page.evaluate(() => globalThis.frameDevelopment.query()),
      async close() {
        // Preserve the page and its original proofs if release must be retried.
        await page.evaluate(() => globalThis.frameDevelopment.close());
        await browser.close();
      },
    };
  } catch (error) {
    await browser.close();
    throw error;
  }
}
