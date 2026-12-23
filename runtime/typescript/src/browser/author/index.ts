import { RealmError } from "../error.js";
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

// Each author Host generates these two commands along with its application operations.
interface AuthorProtocol {
  readonly controlPath: string;
  readonly maximumModuleBytes: number;
  httpRequest(operation: "activate", input: { unit: string }): ApplicationRequest<ExitScope>;
  httpRequest(operation: "sealRealm", input: Record<string, never>): ApplicationRequest<void>;
}

const noContentStatus = 204;

export function connectAuthor(
  bootstrap: Bootstrap,
  protocol: AuthorProtocol,
  observeError?: (error: unknown) => unknown,
) {
  const origin = new URL(bootstrap.origin);
  function applicationURL(path: string): URL {
    const url = new URL(path, origin);
    if (url.origin !== origin.origin) throw new TypeError("author requests require the bootstrap origin");
    return url;
  }
  const credential = bootstrap.credentials.token;
  const maximumMessageBytes = projectNumber(bootstrap.credentials.maxMessageBytes);
  const requests = new Lifetime("author application requests");
  const failures = new ConnectionFailures();

  async function send<T>(request: ApplicationRequest<T>, signal?: AbortSignal): Promise<T> {
    const { method, status, body: requestBody, decode } = request;
    const unanswered = (message: string, cause: unknown) =>
      new RealmError(method === "GET" ? "unavailable" : "outcome_unknown", message, { cause });
    const url = applicationURL(request.path);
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
      throw unanswered("author application response was not observed", cause);
    }
    if (!response.ok) throw new Error(body);
    try {
      if (response.status !== status || (status === noContentStatus && body !== ""))
        throw new TypeError("application response status is invalid");
      return decode(body === "" ? null : parseJSON(body));
    } catch (cause) {
      throw unanswered("author application response is invalid", cause);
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
      const definition = definitions?.find((entry) => entry.id === plan.unit.source.unitId);
      if (!definition) throw new Error("approved module does not export its Unit");
      return definition;
    },
    remote() {
      throw new Error("the author project declares only same-Realm native imports");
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
    /** Prepares a Unit and names the execution that did, which can own queries. */
    activate(unit: string): Promise<ExitScope> {
      return request(protocol.httpRequest("activate", { unit }));
    },
    request,
    query<T>(owner: ExitScope, query: Query<T>): QueryTask<T> {
      return new QueryTask(session, owner, query);
    },
    /** Refuses further requests at once and settles with the Realm, whose exit releases every query. */
    close: retryable(async () => {
      const cancelled = requests.close();
      await session.close();
      await cancelled;
    }),
  };
}
