import { FrameError, Lifetime, type Unit } from "@frame/sdk";
import { parseJSON, projectNumber, stringifyJSON } from "@frame/sdk/json";
import {
  ControlPump,
  readResponseBytes,
  HTTPControl,
  RealmModules,
  Runtime,
} from "@frame/sdk/browser";
import type { Execution } from "@frame/sdk/protocol";
import {
  controlPath,
  decodeHTTPOutput,
  httpOperations,
  httpRequestPath,
  maximumModuleBytes,
  type HTTPInputs,
  type HTTPOutputs,
  type Bootstrap,
} from "../contracts.generated";
import { QueryTask, type Query } from "./query-task";
import { ConnectionFailures } from "./failures";

const maximumQueries = 128;
const noContentStatus = 204;

export function connectAuthor(
  bootstrap: Bootstrap,
  observeError?: (error: unknown) => unknown,
) {
  if (observeError !== undefined && typeof observeError !== "function")
    throw new TypeError("connection error observer must be a function");
  const origin = bootstrap.origin;
  const credential = bootstrap.credentials.token;
  const maximumMessageBytes = projectNumber(
    bootstrap.credentials.maxMessageBytes,
  );
  const application = new Lifetime("author application requests");
  const transport = new Lifetime("author control transport");
  const control = new HTTPControl({
    endpoint: new URL(controlPath, origin).href,
    credential,
    maximumMessageBytes,
    lifetime: transport,
  });
  const modules = new RealmModules(async (unit, signal) => {
    const response = await fetch(new URL(unit.module.path, origin), {
      signal,
      redirect: "error",
      credentials: "omit",
    });
    if (!response.ok) throw new Error("approved module is unavailable");
    const bytes = await readResponseBytes(response, maximumModuleBytes);
    return {
      bytes,
      close() {},
    };
  });
  // This is a projection of identities delivered by the Host, not an instance
  // directory or a provider selector. Runtime owns their objects and exits.
  const executions = new Map<string, Execution>();
  const queries = new Set<QueryTask<unknown>>();
  let closeWork: Promise<void> | undefined;
  const failures = new ConnectionFailures();
  const report = (error: unknown) => {
    failures.report(error, observeError);
  };
  const runtime = new Runtime({
    authority: bootstrap.credentials.authority,
    realm: bootstrap.credentials.realm,
    control,
    proofCapacity: 128,
    async load(unit, owner, plan) {
      const exported = await modules.evaluate(unit, owner, plan);
      const definitions = exported.units as readonly Unit[] | undefined;
      const definition = definitions?.find(
        (entry) => entry.id === unit.instance.source.unitId,
      );
      if (!definition)
        throw new Error("approved module does not export its Unit");
      executions.set(definition.id, plan.execution);
      return definition;
    },
    remote() {
      throw new Error(
        "the author project declares only same-Realm native imports",
      );
    },
  });
  const pump = new ControlPump(runtime, {
    intervalMilliseconds: 5,
    preparationCapacity: 4,
    onError: report,
  });
  const pumping = pump.run().catch((error) => failures.record(error));
  const send = async <K extends keyof HTTPInputs>(
    owner: Lifetime,
    operation: K,
    input: NoInfer<HTTPInputs[K]>,
  ): Promise<HTTPOutputs[K]> => {
    const path = httpRequestPath(operation, input);
    const contract = httpOperations[operation];
    const method: string = contract.method;
    return owner.run(async (signal) => {
      let response: Response;
      let body: string;
      try {
        response = await fetch(new URL(path, origin), {
          method,
          signal,
          redirect: "error",
          credentials: "omit",
          headers: {
            Authorization: `Bearer ${credential}`,
            "Content-Type": "application/json",
          },
          ...(method === "POST" ? { body: stringifyJSON(input) } : {}),
        });
        body =
          response.body === null
            ? ""
            : new TextDecoder("utf-8", { fatal: true }).decode(
                await readResponseBytes(response, maximumMessageBytes),
              );
      } catch (cause) {
        throw new FrameError(
          method === "GET" ? "unavailable" : "outcome_unknown",
          "author application response was not observed",
          { cause },
        );
      }
      if (!response.ok) throw new Error(body);
      try {
        if (
          response.status !== contract.status ||
          (contract.status === noContentStatus && body !== "")
        )
          throw new TypeError("application response status is invalid");
        return decodeHTTPOutput(
          operation,
          body === "" ? null : parseJSON(body),
        );
      } catch (cause) {
        throw new FrameError(
          method === "GET" ? "unavailable" : "outcome_unknown",
          "author application response is invalid",
          { cause },
        );
      }
    });
  };

  const release = async (): Promise<void> => {
    await Promise.all([...queries].map((task) => task.close()));
    // Cancelling an activation only stops its waiter. Seal the original Realm
    // before stopping the pump, including plans the Runtime has not observed.
    await send(transport, "sealRealm", {});
    await pump.close();
    await pumping;
    await application.wait();
    await transport.close();
  };

  return {
    runtime,
    control,
    get failures() {
      return failures.records;
    },
    get omittedFailures() {
      return failures.omitted;
    },
    async activate(unit: string): Promise<void> {
      await send(application, "activate", { unit });
    },
    request<K extends keyof HTTPInputs>(
      operation: K,
      input: NoInfer<HTTPInputs[K]>,
    ) {
      return send(application, operation, input);
    },
    query<T>(unit: string, query: Query<T>): QueryTask<T> {
      application.assertOpen();
      if (queries.size >= maximumQueries)
        throw new FrameError("capacity", "author query capacity reached");
      const execution = executions.get(unit);
      if (!execution) throw new Error(`activate ${unit} before using it`);
      const task = new QueryTask(runtime, control, execution, query, () => {
        queries.delete(task);
      });
      queries.add(task);
      return task;
    },
    close(): Promise<void> {
      if (closeWork) return closeWork;
      const completion = Promise.withResolvers<void>();
      closeWork = completion.promise.catch((error) => {
        closeWork = undefined;
        throw error;
      });
      application.beginClose();
      release().then(completion.resolve, completion.reject);
      return closeWork;
    },
  };
}
