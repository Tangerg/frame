import { contractText } from "../error.js";
import { Lifetime, type Unit } from "@frame/sdk";
import { projectNumber, type JSONNumber } from "@frame/sdk/json";
import { connectRealm } from "../index.js";
import type { ExitScope } from "../../protocol.generated.js";
import { retryable } from "../../retryable.js";
import { ApplicationClient, type ApplicationRequest } from "./application.js";
import { QueryTask, type Query } from "./query-task.js";
import { ConnectionFailures } from "./failures.js";

export type { Query, QueryTask } from "./query-task.js";

interface Bootstrap {
  readonly origin: string;
  readonly credentials: { readonly token: string; readonly maxMessageBytes: JSONNumber };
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
  const credential = bootstrap.credentials.token;
  const maximumMessageBytes = projectNumber(bootstrap.credentials.maxMessageBytes);
  const application = new ApplicationClient({ origin: bootstrap.origin, credential, maximumMessageBytes });
  const requests = new Lifetime("the connection to the application");
  const failures = new ConnectionFailures();

  async function request<T>(request: ApplicationRequest<T>): Promise<T> {
    return requests.run((signal) => application.send(request, signal));
  }

  const session = connectRealm({
    transport: { endpoint: application.url(protocol.controlPath).href, credential, maximumMessageBytes },
    modules: { maximumBytes: protocol.maximumModuleBytes },
    preparationCapacity: 4,
    onError: (error) => failures.report(error, observeError),
    seal: () => application.send(protocol.httpRequest("sealRealm", {})),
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
