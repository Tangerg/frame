import { pathToFileURL } from "node:url";
import {
  maximumRealmReplyBytes,
  maximumRealmRequestBytes,
  realmMethods,
} from "./contracts.generated.ts";

// This is the application Realm, not a process-profile plugin or a second Host.
// The public client owns each conversion, original proof and Runtime shutdown.
const { connect } = await import(pathToFileURL(process.argv[2]).href);
let client;
let closing;
let reference;

function reply(value) {
  const data = JSON.stringify(value) + "\n";
  if (Buffer.byteLength(data) > maximumRealmReplyBytes)
    throw new Error("development reply exceeds its byte budget");
  return new Promise((resolve, reject) => {
    process.stdout.write(data, (error) => {
      if (error) reject(error);
      else resolve();
    });
  });
}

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

async function dispatch(request) {
  const identity = { id: request.id, method: request.method };
  try {
    if (!Number.isInteger(request.id) || request.id < 1)
      throw new Error("development request requires an identity");
    if (request.method === realmMethods.close) {
      closing ??= client.close().catch((error) => {
        closing = undefined;
        throw error;
      });
      await closing;
      await reply(identity);
      process.stdin.destroy();
      return;
    }
    if (closing) throw new Error("development Realm is closing");
    if (request.method === realmMethods.prepare) {
      await client.activate("converter");
      await client.activate("validator");
    } else if (request.method !== realmMethods.query) {
      throw new Error("unknown development request");
    }
    await reply({ ...identity, preview: await query() });
  } catch (error) {
    await reply({ ...identity, error: String(error) });
  }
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

try {
  for await (const line of requests()) {
    const value = JSON.parse(line);
    if (!client) {
      reference = value.reference;
      client = connect(value, (error) => console.error(String(error)));
      continue;
    }
    // A close must reach the same client while an activation or query is waiting.
    // Neither cancellation nor a lost reply redispatches that application query.
    void dispatch(value).catch((error) => console.error(String(error)));
  }
} catch (error) {
  if (error.code !== "ERR_STREAM_PREMATURE_CLOSE" || !closing) throw error;
  // The acknowledged original client close deliberately ended its input stream.
  await closing;
}
if (client && !closing) {
  await client.close();
}
