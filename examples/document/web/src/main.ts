import { RealmError } from "@frame/runtime/browser";
import { ConverterRevisionValues, type ConverterUpdateView, type TaskView } from "./api.generated.ts";
import { converterUpdateDetails } from "./converter-update.ts";
import { ApplicationFailure, DocumentServer } from "./document-server.ts";
import { PreviewConnection } from "./preview-connection.ts";
import "./style.css";

function element<T extends HTMLElement>(id: string): T {
  const found = document.getElementById(id);
  if (!found) throw new Error(`document interface is missing ${id}`);
  return found as T;
}

type TaskSelection = { readonly id: string; view?: TaskView };

class DocumentWorkbench {
  readonly #token = element<HTMLInputElement>("token");
  readonly #task = element<HTMLInputElement>("task");
  readonly #path = element<HTMLInputElement>("path");
  readonly #converterRevision = element<HTMLSelectElement>("converter-revision");
  readonly #converterUpdateId = element<HTMLInputElement>("converter-update-id");
  readonly #converterStatus = element("converter-update-status");
  readonly #converterDetails = element("converter-update-details");
  readonly #download = element<HTMLButtonElement>("download-publication");
  readonly #previewTarget = element("preview");
  readonly #server = new DocumentServer(window.location.href, () => this.#token.value);
  readonly #preview = new PreviewConnection(this.#server, (error) => this.#report(error));
  #selection: TaskSelection = { id: "" };

  constructor() {
    this.#bindConnection();
    this.#bindTask();
    this.#bindConverterUpdate();
  }

  #bindConnection(): void {
    this.#action("connect", async () => {
      await this.#preview.connect();
      this.#showConnection();
    });
    this.#action("reconnect", async () => {
      await this.#preview.reconnect();
      this.#showConnection();
    });
    this.#action("close", async () => {
      const released = this.#preview.close();
      this.#previewTarget.hidden = true;
      element<HTMLButtonElement>("connect").disabled = true;
      element<HTMLButtonElement>("reconnect").disabled = true;
      try {
        await released;
        element<HTMLButtonElement>("reload").disabled = false;
      } finally {
        this.#showConnection();
      }
    });
    this.#action("reload", async () => window.location.reload());
    this.#action("forget-pages", () => this.#preview.forgetOtherPages());
    window.addEventListener("beforeunload", (event) => {
      if (this.#preview.needsRelease) event.preventDefault();
    });
  }

  #bindTask(): void {
    this.#task.addEventListener("input", () => this.#select(this.#task.value));
    this.#action("queue", async () => {
      const selection = this.#selectedTask();
      this.#show(selection, await this.#server.request("queue", { id: selection.id, path: this.#path.value }));
    });
    this.#action("run", () => this.#run(this.#selectedTask()));
    this.#action("convert", async () => {
      const selection = this.#selectedTask();
      await this.#server.request("queue", { id: selection.id, path: this.#path.value });
      await this.#run(selection);
    });
    this.#action("observe", async () => {
      const selection = this.#selectedTask();
      this.#show(selection, await this.#server.request("task", { id: selection.id }));
    });
    this.#action("cancel", async () => {
      const selection = this.#selectedTask();
      const { id } = selection;
      await this.#server.request("cancel", { id });
      this.#show(selection, await this.#server.request("task", { id }));
    });
    this.#action(this.#download.id, () => this.#downloadPublication());
  }

  #bindConverterUpdate(): void {
    for (const revision of ConverterRevisionValues) {
      const option = document.createElement("option");
      option.value = revision;
      option.textContent = revision;
      this.#converterRevision.add(option);
    }
    this.#converterUpdateId.addEventListener("input", () => this.#resetConverterView());
    this.#converterAction("start-converter-update", () => this.#beginConverterUpdate());
    this.#converterAction("continue-converter-update", () =>
      this.#server.request("continueConverterUpdate", { id: this.#updateId() }),
    );
    this.#converterAction("observe-converter-update", () =>
      this.#server.request("converterUpdate", { id: this.#updateId() }),
    );
  }

  async #beginConverterUpdate(): Promise<ConverterUpdateView> {
    const revision = ConverterRevisionValues.find((value) => value === this.#converterRevision.value);
    if (!revision) throw new Error("Select a converter revision.");
    const id = crypto.randomUUID();
    try {
      const update = await this.#server.request("beginConverterUpdate", { id, revision, path: this.#path.value });
      this.#converterUpdateId.value = update.id;
      return update;
    } catch (error) {
      if (error instanceof RealmError && error.code === "outcome_unknown") {
        this.#converterUpdateId.value = id;
        this.#resetConverterView();
      }
      throw error;
    }
  }

  async #run(selection: TaskSelection): Promise<void> {
    let task: TaskView;
    try {
      task = await this.#server.request("run", { id: selection.id });
    } catch (error) {
      if (error instanceof ApplicationFailure && error.task) this.#show(selection, error.task);
      throw error;
    }
    if (this.#show(selection, task) && task.result && !task.result.publication) {
      const current = () => this.#selection === selection;
      await this.#preview.mount(task.result.converted, this.#previewTarget, current);
      if (current() && !this.#preview.closing) this.#previewTarget.hidden = false;
    }
  }

  #select(id: string): TaskSelection {
    if (this.#selection.id === id) return this.#selection;
    const previous = this.#selection;
    const selection = { id };
    this.#selection = selection;
    this.#previewTarget.hidden = true;
    this.#renderTask();
    if (previous.view) void this.#preview.releasePreview().catch((error) => this.#report(error));
    return selection;
  }

  #show(selection: TaskSelection, task: TaskView): boolean {
    if (this.#selection !== selection || task.id !== selection.id) return false;
    selection.view = task;
    this.#renderTask();
    return true;
  }

  #renderTask(): void {
    const { id, view } = this.#selection;
    const published = view?.result?.publication;
    this.#download.hidden = !published;
    let status = id ? `${id}: not loaded` : "No task selected";
    if (view) {
      status = `${id}: ${view.state}`;
      if (view.runStatus) status += ` / ${view.runStatus}`;
      if (view.failure) status += ` — ${view.failure}`;
      if (published) status += ` — Published ${published.bytes} bytes`;
    }
    element("status").textContent = status;
    element("binding").textContent =
      view?.binding.units
        .map((unit) => `${unit.source.installationId}/${unit.source.unitId}\n${unit.source.release.slice(0, 20)}`)
        .join("\n\n") ?? "No task loaded";
    const diagnostics = document.createDocumentFragment();
    for (const item of view?.result?.diagnostics ?? []) {
      const row = document.createElement("li");
      row.textContent = `${item.rule}: ${item.message}`;
      diagnostics.append(row);
    }
    element("diagnostics").replaceChildren(diagnostics);
  }

  async #downloadPublication(): Promise<void> {
    const publication = this.#selection.view?.result?.publication;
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

  #selectedTask(): TaskSelection {
    if (!this.#task.value) this.#task.value = crypto.randomUUID();
    return this.#select(this.#task.value);
  }

  #updateId(): string {
    const id = this.#converterUpdateId.value.trim();
    if (!id) throw new Error("Enter an update ID.");
    return id;
  }

  #resetConverterView(): void {
    this.#converterStatus.textContent = "Choose Refresh update to see its status.";
    this.#converterDetails.replaceChildren();
  }

  #converterAction(id: string, work: () => Promise<ConverterUpdateView>): void {
    this.#action(id, async () => {
      const controls = element<HTMLFieldSetElement>("converter-update-controls");
      controls.disabled = true;
      try {
        const update = await work();
        const conclusion = update.commit ? ` · ${update.commit}` : "";
        const text = `Update ${update.id} · revision ${update.revision} · ${update.phase}${conclusion}`;
        if (this.#converterStatus.textContent !== text) this.#converterStatus.textContent = text;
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
    if (signal.aborted && (error === signal.reason || (error instanceof Error && error.cause === signal.reason))) {
      return;
    }
    element("error").textContent = error instanceof Error ? error.message : String(error);
    element("forget-pages").hidden = !(error instanceof ApplicationFailure && error.code === "preview_unreleased");
  }

  #action(id: string, work: () => Promise<void>): void {
    const button = element<HTMLButtonElement>(id);
    button.addEventListener("click", () => {
      button.disabled = true;
      element("error").textContent = "";
      element("forget-pages").hidden = true;
      void work()
        .catch((error) => this.#report(error))
        .finally(() => {
          button.disabled = (id === "connect" || id === "reconnect") && this.#preview.closing;
        });
    });
  }
}

new DocumentWorkbench();
