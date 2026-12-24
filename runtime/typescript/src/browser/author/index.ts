import { contractText, requestFailure } from "../error.js";
import { Lifetime, type Unit } from "@frame/sdk";
import { parseJSON, projectNumber, type JSONNumber } from "@frame/sdk/json";
import { connectRealm } from "../index.js";
import { readResponseBytes } from "@frame/sdk/browser";
import type { ExitScope } from "../../protocol.generated.js";
import { retryable } from "../../retryable.js";
import { QueryTask, type Query } from "./query-task.js";
import { ConnectionFailures } from "./failures.js";

export type { Query, QueryTask } from "./query-task.js";

interface Bootstrap {
  readonly origin: string;
  readonly credentials: { readonly token: string; readonly maxMessageBytes: JSONNumber };
}

interface ApplicationRequest<T> {
  readonly method: "GET" | "POST";
  readonly path: string;
  readonly status: number;
  readonly body?: string;
  decode(value: unknown): T;
}

interface AuthorProtocol {
  readonly controlPath: string;
  readonly maximumModuleBytes: number;
  httpRequest(operation: "activate", input: { unit: string }): ApplicationRequest<ExitScope>;
  httpRequest(operation: "sealRealm", input: Record<string, never>): ApplicationRequest<void>;
}

export function connectAuthor(
  bootstrap: Bootstrap,
  protocol: AuthorProtocol,
  observeError?: (error: unknown) => unknown,
) {
  const origin = new URL(bootstrap.origin);
  function applicationURL(path: string): URL {
    const url = new URL(path, origin);
    if (url.origin !== origin.origin)
      throw new TypeError(`the path ${path} leads to another origin than ${origin.origin}`);
    return url;
  }
  const credential = bootstrap.credentials.token;
  const maximumMessageBytes = projectNumber(bootstrap.credentials.maxMessageBytes);
  const requests = new Lifetime("the connection to the application");
  const failures = new ConnectionFailures();

  async function send<T>(request: ApplicationRequest<T>, signal?: AbortSignal): Promise<T> {
    const { method, path, status, body: requestBody, decode } = request;
    const unanswered = (problem: string, cause: unknown) =>
      requestFailure(`${method} ${path}`, method !== "GET", problem, cause);
    const url = applicationURL(path);
    let response: Response;
    let body: string;
    try {
      response = await fetch(url, {
        method,
        signal,
        redirect: "error",
        credentials: "omit",
        headers: { Authorization: `Bearer ${credential}`, "Content-Type": "application/json" },
        body: requestBody,
      });
      body =
        response.body === null
          ? ""
          : new TextDecoder("utf-8", { fatal: true }).decode(await readResponseBytes(response, maximumMessageBytes));
    } catch (cause) {
      throw unanswered("the answer did not arrive", cause);
    }
    if (!response.ok) throw new Error(`${method} ${path} failed with status ${response.status}: ${body}`);
    try {
      if (response.status !== status) throw new TypeError(`its status is ${response.status}, not ${status}`);
      return decode(body === "" ? null : parseJSON(body));
    } catch (cause) {
      throw unanswered("the answer is not valid", cause);
    }
  }

  async function request<T>(request: ApplicationRequest<T>): Promise<T> {
    return requests.run((signal) => send(request, signal));
  }

  const session = connectRealm({
    transport: { endpoint: applicationURL(protocol.controlPath).href, credential, maximumMessageBytes },
    modules: { maximumBytes: protocol.maximumModuleBytes },
    preparationCapacity: 4,
    proofCapacity: 128,
    onError: (error) => failures.report(error, observeError),
    seal: () => send(protocol.httpRequest("sealRealm", {})),
    async load(plan, owner, modules) {
      const exported = await modules.evaluate(plan, owner);
      const definitions = exported.units as readonly Unit[] | undefined;
      const { source, module } = plan.unit;
      const definition = definitions?.find((entry) => entry.id === source.unitId);
      if (!definition) throw new Error(`the module ${module.path} does not export the unit ${source.unitId}`);
      return definition;
    },
    remote({ source }) {
      throw new Error(`an author project cannot import ${contractText(source.contract)} from outside its page`);
    },
  });

  return {
    session,
    get failures() {
      return failures.records;
    },
    get omittedFailures() {
      return failures.omitted;
    },
    /** Prepares a Unit and returns its execution, which can own queries. */
    activate(unit: string): Promise<ExitScope> {
      return request(protocol.httpRequest("activate", { unit }));
    },
    request,
    query<T>(owner: ExitScope, query: Query<T>): QueryTask<T> {
      return new QueryTask(session, owner, query);
    },
    /** Closing the Realm also releases every query. A close that failed can be repeated. */
    close: retryable(async () => {
      const cancelled = requests.close();
      await session.close();
      await cancelled;
    }),
  };
}
