import { bindComponent, mount } from "@frame/runtime/react";
import { useLifetime } from "@frame/sdk/react";

if (![bindComponent, mount, useLifetime].every((v) => typeof v === "function")) {
  throw new Error("broken React integration");
}
