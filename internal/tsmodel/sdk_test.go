package tsmodel_test

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/internal/tsmodel"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestAuthorProjectionMatchesGoContractReferences(t *testing.T) {
	base := frame.ContractRef{Name: "example.files", Version: "1", Digest: framevalue.Hash([]byte("files")), Kind: frame.ServiceKind, Mode: frame.NativeMode}
	type sample struct {
		Ref   frame.ContractRef `json:"ref"`
		Valid bool              `json:"valid"`
		Same  bool              `json:"same"`
	}
	var samples []sample
	add := func(ref frame.ContractRef) {
		samples = append(samples, sample{Ref: ref, Valid: ref.Validate() == nil, Same: ref == base})
	}
	add(base)
	for _, name := range []string{"", "x\u0085y", "x\x00y", "\ufeffx", strings.Repeat("界", frame.MaxNameBytes/3), strings.Repeat("界", frame.MaxNameBytes/3+1)} {
		ref := base
		ref.Name = name
		add(ref)
	}
	ref := base
	ref.Version = "2"
	add(ref)
	ref.Version = "two words"
	add(ref)
	ref = base
	ref.Digest = framevalue.Hash([]byte("another"))
	add(ref)
	ref.Digest = framevalue.Digest{}
	add(ref)
	for _, kind := range append(base.Kind.JSONSchemaEnum(), "other") {
		for _, mode := range append(base.Mode.JSONSchemaEnum(), "other") {
			ref := base
			ref.Kind, ref.Mode = frame.ContractKind(kind), frame.ContractMode(mode)
			add(ref)
		}
	}

	var projected bytes.Buffer
	testcheck.NoError(t, tsmodel.WriteSDK(&projected))
	published, err := os.ReadFile("../../sdk/typescript/src/author.generated.ts")
	testcheck.NoError(t, err)
	if !bytes.Equal(projected.Bytes(), published) {
		t.Fatal("author projection differs from sdk/go, run go generate ./scripts")
	}
	input, err := json.Marshal(samples)
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", "--import", "../../scripts/testdata/sdk-source.mjs", "--input-type=module", "-e", `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { ContractKindValues, ContractModeValues, Event, Point, Service, sameContract } from "@frame/sdk";
const samples = JSON.parse(readFileSync(0, "utf8"));
const contracts = new Map([["service", Service], ["point", Point], ["event", Event]]);
assert.ok(Object.isFrozen(ContractKindValues) && Object.isFrozen(ContractModeValues));
for (const {ref, valid, same} of samples) {
  assert.equal(sameContract(ref, samples[0].ref), same, JSON.stringify(ref));
  const Declaration = contracts.get(ref.kind) ?? Service;
  if (valid) assert.deepEqual(new Declaration(ref).ref, ref);
  else assert.throws(() => new Declaration(ref), undefined, JSON.stringify(ref));
}
`)
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("author declarations disagree with Go: %s\n%v", output, err)
	}
}
