import { FrameError } from "@frame/sdk";
import {
  ConverterRevisionValues,
  type ConverterUpdateView,
  type TaskView,
} from "./api.generated.ts";
import { converterUpdateDetails } from "./converter-update.ts";
import { DocumentServer } from "./document-server.ts";
import { PreviewConnection } from "./preview-connection.ts";
import "./style.css";

function element<T extends HTMLElement>(id: string): T {
  const found = document.getElementById(id);
  if (!found) throw new Error(`document interface is missing ${id}`);
  return found as T;
}

class DocumentWorkbench {
  readonly #token = element<HTMLInputElement>("token");
  readonly #task = element<HTMLInputElement>("task");
  readonly #path = element<HTMLInputElement>("path");
  readonly #converterRevision =
    element<HTMLSelectElement>("converter-revision");
  readonly #converterUpdateId = element<HTMLInputElement>(
    "converter-update-id",
  );
  readonly #converterStatus = element("converter-update-status");
  readonly #converterDetails = element("converter-update-details");
  readonly #download = element<HTMLButtonElement>("download-publication");
  readonly #server = new DocumentServer(
    window.location.href,
    () => this.#token.value,
  );
  readonly #preview = new PreviewConnection(this.#server, (error) =>
    this.#report(error),
  );
  #presentedTask?: TaskView;

  constructor() {
    this.#action("connect", async () => {
      element("connection-state").textContent = await this.#preview.connect();
    });
    this.#action("reconnect", async () => {
      element("connection-state").textContent = await this.#preview.reconnect();
    });
    this.#action("queue", async () => {
      this.#show(
        await this.#server.request("queue", {
          id: this.#taskId(),
          path: this.#path.value,
        }),
      );
    });
    this.#action("run", () => this.#run(this.#taskId()));
    this.#action("convert", async () => {
      const command = { id: this.#taskId(), path: this.#path.value };
      await this.#server.request("queue", command);
      await this.#run(command.id);
    });
    this.#action("observe", async () => {
      this.#show(await this.#server.request("task", { id: this.#taskId() }));
    });
    this.#action(this.#download.id, () => this.#downloadPublication());
    this.#task.addEventListener("input", () => {
      this.#presentedTask = undefined;
      this.#download.hidden = true;
    });
    this.#action("cancel", async () => {
      const id = this.#taskId();
      await this.#server.request("cancel", { id });
      this.#show(await this.#server.request("task", { id }));
    });
    this.#action("close", async () => {
      const released = this.#preview.close();
      element<HTMLButtonElement>("connect").disabled = true;
      element<HTMLButtonElement>("reconnect").disabled = true;
      await released;
      element<HTMLButtonElement>("reload").disabled = false;
      this.#showConnection();
    });
    this.#action("reload", async () =>
      this.#preview.reload(() => window.location.reload()),
    );
    for (const revision of ConverterRevisionValues) {
      const option = document.createElement("option");
      option.value = revision;
      option.textContent = revision;
      this.#converterRevision.add(option);
    }
    this.#converterAction("start-converter-update", async () => {
      const revision = ConverterRevisionValues.find(
        (value) => value === this.#converterRevision.value,
      );
      if (!revision) throw new Error("Select a converter revision.");
      const id = crypto.randomUUID();
      try {
        const update = await this.#server.request("beginConverterUpdate", {
          id,
          revision,
          path: this.#path.value,
        });
        this.#converterUpdateId.value = update.id;
        return update;
      } catch (error) {
        if (error instanceof FrameError && error.code === "outcome_unknown") {
          this.#converterUpdateId.value = id;
          this.#resetConverterView();
        }
        throw error;
      }
    });
    this.#converterAction("continue-converter-update", () =>
      this.#server.request("continueConverterUpdate", { id: this.#updateId() }),
    );
    this.#converterAction("observe-converter-update", () =>
      this.#server.request("converterUpdate", { id: this.#updateId() }),
    );
    this.#converterUpdateId.addEventListener("input", () =>
      this.#resetConverterView(),
    );
    window.addEventListener("beforeunload", (event) => {
      if (this.#preview.needsRelease) event.preventDefault();
    });
  }

  async #run(id: string): Promise<void> {
    const task = await this.#server.request("run", { id });
    this.#show(task);
    if (
      task.id === this.#task.value &&
      task.result &&
      !task.result.publication
    ) {
      await this.#preview.mount(
        task.result.converted,
        element("preview"),
        () => task.id === this.#task.value,
      );
    }
  }

  #show(task: TaskView): void {
    if (task.id !== this.#task.value) return;
    this.#presentedTask = task;
    const published = task.result?.publication;
    this.#download.hidden = !published;
    element("status").textContent =
      `${task.id}: ${task.state}${task.runStatus ? " / " + task.runStatus : ""}${task.failure ? ` — ${task.failure}` : ""}${published ? ` — Published ${published.bytes} bytes` : ""}`;
    element("binding").textContent = task.binding.units
      .map(
        (unit) =>
          `${unit.source.installationId}/${unit.source.unitId}\n${unit.source.release.slice(0, 20)}`,
      )
      .join("\n\n");
    const list = element("diagnostics");
    list.replaceChildren();
    for (const item of task.result?.diagnostics ?? []) {
      const row = document.createElement("li");
      row.textContent = `${item.rule}: ${item.message}`;
      list.append(row);
    }
  }

  async #downloadPublication(): Promise<void> {
    const publication = this.#presentedTask?.result?.publication;
    if (!publication) return;
    const blob = await this.#server.readPublication(publication);
    const href = URL.createObjectURL(blob);
    try {
      const link = document.createElement("a");
      link.href = href;
      link.download = publication.filename;
      link.click();
    } finally {
      setTimeout(() => URL.revokeObjectURL(href), 0);
    }
  }

  #showConnection(): void {
    element("connection-state").textContent = this.#preview.description;
  }

  #taskId(): string {
    if (!this.#task.value) this.#task.value = crypto.randomUUID();
    return this.#task.value;
  }

  #updateId(): string {
    const id = this.#converterUpdateId.value.trim();
    if (!id) throw new Error("Enter the original update ID.");
    return id;
  }

  #resetConverterView(): void {
    this.#converterStatus.textContent = "Refresh to observe this update.";
    this.#converterDetails.replaceChildren();
  }

  #converterAction(id: string, work: () => Promise<ConverterUpdateView>): void {
    this.#action(id, async () => {
      const controls = element<HTMLFieldSetElement>(
        "converter-update-controls",
      );
      controls.disabled = true;
      try {
        const update = await work();
        const conclusion = update.commit ? ` · ${update.commit}` : "";
        const text = `Update ${update.id} · revision ${update.revision} · ${update.phase}${conclusion}`;
        if (this.#converterStatus.textContent !== text)
          this.#converterStatus.textContent = text;
        this.#converterDetails.replaceChildren(
          ...converterUpdateDetails(update).map((detail) => {
            const row = document.createElement("li");
            row.textContent = detail;
            return row;
          }),
        );
      } finally {
        controls.disabled = false;
      }
    });
  }

  #report(error: unknown): void {
    const signal = this.#preview.signal;
    if (
      signal.aborted &&
      (error === signal.reason ||
        (error instanceof Error && error.cause === signal.reason))
    )
      return;
    element("error").textContent =
      error instanceof Error ? error.message : String(error);
  }

  #action(id: string, work: () => Promise<void>): void {
    const button = element<HTMLButtonElement>(id);
    button.addEventListener("click", () => {
      button.disabled = true;
      element("error").textContent = "";
      void work()
        .catch((error) => this.#report(error))
        .finally(() => {
          button.disabled =
            (id === "connect" || id === "reconnect") && this.#preview.closing;
        });
    });
  }
}

new DocumentWorkbench();
