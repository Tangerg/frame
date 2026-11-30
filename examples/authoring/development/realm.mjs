import {
  maximumRealmReplyBytes,
  maximumRealmRequestBytes,
  realmMethods,
} from "./contracts.generated.ts";
import { previewSession } from "./preview.mjs";

// This is the application Realm, not a process-profile plugin or a second Host.
// The public client owns each conversion, original proof and Runtime shutdown.
async function openPreview(bootstrap) {
  const clientURL = new URL(bootstrap.clientPath, bootstrap.origin).href;
  const executable = process.env.FRAME_CHROME_EXECUTABLE;
  if (executable) {
    const { openChromium } = await import("./chromium.mjs");
    return await openChromium(executable, clientURL, bootstrap);
  }
  const response = await fetch(clientURL);
  if (!response.ok)
    throw new Error(`development client returned HTTP ${response.status}`);
  const source = Buffer.from(await response.arrayBuffer()).toString("base64");
  const { connect } = await import("data:text/javascript;base64," + source);
  return previewSession(connect(bootstrap, report), bootstrap.reference);
}

function report(error) {
  console.error(String(error));
}

function encodeReply(value) {
  const data = JSON.stringify(value) + "\n";
  if (Buffer.byteLength(data) > maximumRealmReplyBytes)
    throw new Error("development reply exceeds its byte budget");
  return data;
}

function writeReply(data) {
  return new Promise((resolve, reject) => {
    process.stdout.write(data, (error) => {
      if (error) reject(error);
      else resolve();
    });
  });
}

async function dispatch(preview, request) {
  const identity = { id: request.id, method: request.method };
  let data;
  try {
    if (!Number.isInteger(request.id) || request.id < 1)
      throw new Error("development request requires an identity");
    let result = identity;
    if (request.method === realmMethods.close) {
      await preview.close();
    } else if (request.method === realmMethods.prepare) {
      result = { ...identity, preview: await preview.prepare() };
    } else if (request.method === realmMethods.query) {
      result = { ...identity, preview: await preview.query() };
    } else {
      throw new Error("unknown development request");
    }
    data = encodeReply(result);
  } catch (error) {
    await writeReply(encodeReply({ ...identity, error: String(error) }));
    return false;
  }
  await writeReply(data);
  return request.method === realmMethods.close;
}

async function* requests() {
  let pending = Buffer.alloc(0);
  for await (const chunk of process.stdin) {
    pending = Buffer.concat([pending, chunk]);
    let boundary;
    while ((boundary = pending.indexOf(10)) !== -1) {
      if (boundary + 1 > maximumRealmRequestBytes)
        throw new Error("development request exceeds its byte budget");
      yield new TextDecoder("utf-8", { fatal: true }).decode(
        pending.subarray(0, boundary),
      );
      pending = pending.subarray(boundary + 1);
    }
    if (pending.length >= maximumRealmRequestBytes)
      throw new Error("development request exceeds its byte budget");
  }
  if (pending.length !== 0) throw new Error("incomplete development request");
}

async function serve() {
  const input = requests();
  const opening = await input.next();
  if (opening.done) return;
  const bootstrap = JSON.parse(opening.value);
  const preview = await openPreview(bootstrap);
  for await (const line of input) {
    const request = JSON.parse(line);
    // Close joins the original client while its admitted preview may still be running.
    if (request.method === realmMethods.close) {
      if (await dispatch(preview, request)) return;
    } else {
      void dispatch(preview, request).catch(report);
    }
  }
  await preview.close();
}

await serve();
