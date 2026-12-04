import { expect, it, vi } from "vitest";
import { defineUnit, optional, Service, type Setup } from "../index.js";
import type { Import } from "../protocol.generated.js";
import { Runtime, type RuntimeOptions } from "./runtime.js";
import {
  authority,
  digest,
  fixture,
  plan,
  realm,
  ref,
  unit,
} from "./runtime.test.fixture.js";

const files = new Service<unknown>({
  ...ref("test.remote-files"),
  mode: "portable",
});

function remoteImport(): Import {
  return {
    slot: "files",
    remote: {
      source: {
        installationId: "files",
        release: digest,
        unitId: "backend",
        export: "files",
        contract: files.ref,
      },
      token: "original-route",
    },
  };
}

function importFixture(config: {
  declaration: "required" | "optional";
  implementation: unknown;
  binding: Import;
}) {
  const slots = {
    files: config.declaration === "optional" ? optional(files) : files,
  };
  const setup = vi.fn((_context: Setup<typeof slots>) => ({}));
  const close = vi.fn();
  const definition = defineUnit({
    id: "consumer",
    imports: slots,
    exports: {},
    setup,
  });
  const { control } = fixture({});
  const remote = vi.fn<RuntimeOptions["remote"]>((_binding, owner) => {
    owner.cleanup(close, "remote client");
    return config.implementation as NonNullable<unknown>;
  });
  const runtime = new Runtime({
    authority,
    realm,
    control,
    proofCapacity: 8,
    load: () => definition,
    remote,
  });
  const approved = plan(
    "consumer",
    unit("consumer", "consumer", [], [config.binding]),
  );
  return { runtime, control, remote, setup, close, approved };
}

for (const declaration of ["required", "optional"] as const) {
  it.each([null, undefined])(
    `rejects a missing remote implementation before setup for a ${declaration} slot: %s`,
    async (implementation) => {
      const f = importFixture({
        declaration,
        implementation,
        binding: remoteImport(),
      });
      try {
        await expect(f.runtime.prepare(f.approved)).rejects.toMatchObject({
          code: "contract_mismatch",
        });
        expect(f.setup).not.toHaveBeenCalled();
        expect(f.control.ready).not.toHaveBeenCalled();
        expect(f.close).toHaveBeenCalledOnce();
      } finally {
        await f.runtime.close();
      }
    },
  );
}

it.each([0, false])(
  "preserves the selected non-null remote implementation: %s",
  async (implementation) => {
    const f = importFixture({
      declaration: "required",
      implementation,
      binding: remoteImport(),
    });
    try {
      await f.runtime.prepare(f.approved);
      expect(f.setup).toHaveBeenCalledOnce();
      expect(f.setup.mock.calls[0]![0].imports.files).toBe(implementation);
    } finally {
      await f.runtime.close();
    }
  },
);

it("uses undefined only when the Host admitted an optional absence", async () => {
  const f = importFixture({
    declaration: "optional",
    implementation: undefined,
    binding: { slot: "files", absent: files.ref },
  });
  try {
    await f.runtime.prepare(f.approved);
    expect(f.remote).not.toHaveBeenCalled();
    expect(f.setup.mock.calls[0]![0].imports.files).toBeUndefined();
  } finally {
    await f.runtime.close();
  }
});

it.each([
  { slot: "files" },
  { ...remoteImport(), absent: files.ref },
  {
    slot: "files",
    local: { instanceId: "provider", name: "files", contract: files.ref },
    remote: remoteImport().remote!,
  },
])(
  "refuses a missing or ambiguous import source before Host admission",
  async (binding) => {
    const f = importFixture({
      declaration: "optional",
      implementation: false,
      binding,
    });
    try {
      await expect(f.runtime.prepare(f.approved)).rejects.toMatchObject({
        code: "invalid_plan",
      });
      expect(f.control.admitPlan).not.toHaveBeenCalled();
      expect(f.remote).not.toHaveBeenCalled();
      expect(f.setup).not.toHaveBeenCalled();
    } finally {
      await f.runtime.close();
    }
  },
);

it("refuses a selected remote native contract before Host admission", async () => {
  const remote = remoteImport().remote!;
  const f = importFixture({
    declaration: "optional",
    implementation: false,
    binding: {
      slot: "files",
      remote: {
        ...remote,
        source: {
          ...remote.source,
          contract: { ...files.ref, mode: "native" },
        },
      },
    },
  });
  try {
    await expect(f.runtime.prepare(f.approved)).rejects.toMatchObject({
      code: "contract_mismatch",
    });
    expect(f.control.admitPlan).not.toHaveBeenCalled();
    expect(f.remote).not.toHaveBeenCalled();
  } finally {
    await f.runtime.close();
  }
});

it.each([
  { slot: "late", absent: files.ref },
  { slot: "late", absent: ref("wrong-contract") },
  { slot: "undeclared", absent: files.ref },
])(
  "validates every module slot before opening any remote provider",
  async (late) => {
    const setup = vi.fn(() => ({}));
    const definition = defineUnit({
      id: "consumer",
      imports: { files, late: files },
      exports: {},
      setup,
    });
    const { control } = fixture({});
    const remote = vi.fn(() => ({}));
    const runtime = new Runtime({
      authority,
      realm,
      control,
      proofCapacity: 4,
      load: () => definition,
      remote,
    });
    try {
      await expect(
        runtime.prepare(
          plan(
            "instance",
            unit("docs", "consumer", [], [remoteImport(), late]),
          ),
        ),
      ).rejects.toMatchObject({ code: "contract_mismatch" });
      expect(remote).not.toHaveBeenCalled();
      expect(setup).not.toHaveBeenCalled();
      expect(control.ready).not.toHaveBeenCalled();
    } finally {
      await runtime.close();
    }
  },
);
