/// <reference types="node" preserve="true" />
export {
  Capability,
  admitCallerInvocation,
  CONFLICT_CODE,
  digestJSON,
  identifyJSON,
  exactFields,
  validCommandID,
} from "./contract.js";
export type { Client, RequestOptions, CallContext, Handlers } from "./contract.js";
export type {
  MethodKind,
  MethodDescriptor,
  CapabilityDescriptor,
  Invocation,
  Target,
  ExportRef,
} from "./profile.generated.js";
export { captureDescriptor } from "./limits.js";
export { compileSchema, SchemaMismatch } from "./schema.js";
export { ProcessError, type ProcessErrorCode } from "./peer.js";
export { optional, collection, type Activation, type ProcessUnit, type Provider } from "./unit.js";
export { serve, type ServeOptions } from "./serve.js";
