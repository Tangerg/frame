import { fileURLToPath } from "node:url";
import { chromium } from "playwright";

export async function openChromium(executablePath, clientPath, bootstrap) {
  const browser = await chromium.launch({ executablePath });
  try {
    const page = await browser.newPage();
    page.on("pageerror", (error) => console.error(String(error)));
    page.on("console", (message) => {
      if (message.type() === "error") console.error(message.text());
    });
    const clientURL = new URL("/_development/client.mjs", bootstrap.origin)
      .href;
    const previewURL = new URL("/_development/preview.mjs", bootstrap.origin)
      .href;
    await page.route(clientURL, (route) =>
      route.fulfill({ path: clientPath, contentType: "text/javascript" }),
    );
    await page.route(previewURL, (route) =>
      route.fulfill({
        path: fileURLToPath(new URL("./preview.mjs", import.meta.url)),
        contentType: "text/javascript",
      }),
    );
    await page.goto(bootstrap.origin);
    await page.evaluate(
      async ({ bootstrap, clientURL, previewURL }) => {
        const { connect } = await import(clientURL);
        const { previewSession } = await import(previewURL);
        const client = connect(bootstrap, (error) =>
          console.error(String(error)),
        );
        globalThis.framePreview = previewSession(client, bootstrap.reference);
      },
      { bootstrap, clientURL, previewURL },
    );
    return {
      prepare: () => page.evaluate(() => globalThis.framePreview.prepare()),
      query: () => page.evaluate(() => globalThis.framePreview.query()),
      async close() {
        // Preserve the page and its original proofs if release must be retried.
        await page.evaluate(() => globalThis.framePreview.close());
        await browser.close();
      },
    };
  } catch (error) {
    await browser.close();
    throw error;
  }
}
