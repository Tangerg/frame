import { Capability, PROTOCOL, type MethodDescriptor } from "./contract.js";

export function admittedMethod(descriptor: MethodDescriptor) {
  const capability = new Capability({
    protocol: PROTOCOL,
    reference: "test.method",
    methods: [descriptor],
  });
  return capability.method(capability.descriptor.methods[0]!.name);
}

export function admitOutputSchema(output: unknown) {
  return admittedMethod({
    name: "read",
    kind: "query",
    description: "",
    input: { type: "string" },
    output,
  }).admitOutput;
}
