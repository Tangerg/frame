import { maximumRealmReplyBytes, maximumRealmRequestBytes, realmMethods } from "./contracts.generated.ts";

async function openSession(bootstrap, executable) {
  const clientURL = new URL(bootstrap.clientPath, bootstrap.origin).href;
  if (executable) {
    const { openChromium } = await import("./chromium.mjs");
    return await openChromium(executable, clientURL, bootstrap);
  }
  const response = await fetch(clientURL);
  if (!response.ok) throw new Error(`loading ${clientURL} failed with status ${response.status}`);
  const source = Buffer.from(await response.arrayBuffer()).toString("base64");
  const { openDevelopment } = await import("data:text/javascript;base64," + source);
  return await openDevelopment(bootstrap, report);
}

function report(error) {
  console.error(String(error));
}

function encodeReply(value) {
  const data = JSON.stringify(value) + "\n";
  const bytes = Buffer.byteLength(data);
  if (bytes > maximumRealmReplyBytes) {
    throw new Error(`the reply has ${bytes} bytes; the limit is ${maximumRealmReplyBytes}`);
  }
  return data;
}

function writeReply(data) {
  return new Promise((resolve, reject) => {
    process.stdout.write(data, (error) => {
      if (error) {
        reject(error);
      } else {
        resolve();
      }
    });
  });
}

async function dispatch(session, request) {
  const { id } = request;
  let data;
  try {
    let result;
    if (request.method === realmMethods.close) {
      await session.close();
    } else if (request.method === realmMethods.prepare) {
      result = await session.prepare();
    } else if (request.method === realmMethods.query) {
      result = await session.query();
    } else {
      throw new Error(`there is no method ${request.method}`);
    }
    data = encodeReply({ id, result });
  } catch (error) {
    await writeReply(encodeReply({ id, error: String(error) }));
    return false;
  }
  await writeReply(data);
  return request.method === realmMethods.close;
}

async function* requests() {
  const tooLong = `a request has more than ${maximumRealmRequestBytes} bytes`;
  let pending = Buffer.alloc(0);
  for await (const chunk of process.stdin) {
    pending = Buffer.concat([pending, chunk]);
    let boundary;
    while ((boundary = pending.indexOf(10)) !== -1) {
      if (boundary + 1 > maximumRealmRequestBytes) throw new Error(tooLong);
      yield new TextDecoder("utf-8", { fatal: true }).decode(pending.subarray(0, boundary));
      pending = pending.subarray(boundary + 1);
    }
    if (pending.length >= maximumRealmRequestBytes) throw new Error(tooLong);
  }
  if (pending.length !== 0) throw new Error("the input ended in the middle of a request");
}

async function serve() {
  const input = requests();
  const opening = await input.next();
  if (opening.done) return;
  const bootstrap = JSON.parse(opening.value);
  const executable = process.env.FRAME_CHROME_EXECUTABLE;
  await writeReply(encodeReply({ documentInProcess: !executable }));
  const session = await openSession(bootstrap, executable);
  for await (const line of input) {
    const request = JSON.parse(line);
    if (request.method === realmMethods.close) {
      if (await dispatch(session, request)) return;
    } else {
      void dispatch(session, request).catch(report);
    }
  }
  await session.close();
}

await serve();
