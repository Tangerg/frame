package contractgen

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestGeneratedAliasChainsHaveOneDeterministicOwner(t *testing.T) {
	const schema = `{
			"$defs":{
				"example.Public":{"$ref":"#/$defs/example.first"},
				"example.first":{"$ref":"#/$defs/example.second"},
				"example.second":{"$ref":"#/$defs/example.third"},
				"example.third":{"$ref":"#/$defs/example.text"},
				"example.text":{"type":"string"}
			},
			"type":"object",
			"properties":{
				"head":{"$ref":"#/$defs/example.Public"},
				"middle":{"$ref":"#/$defs/example.second"},
				"tail":{"$ref":"#/$defs/example.text"}
			},
			"required":["head","middle","tail"],
			"additionalProperties":false
		}`
	directory := t.TempDir()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(directory, name))
		testcheck.NoError(t, err)
		return data
	}
	original := make(map[string][]byte)
	for iteration := range 24 {
		generateConsumer(t, directory, []projectionSample{{name: "read", schema: schema}})
		for _, name := range []string{"schema/schema.json", "methods.generated.ts", "types.go"} {
			data := read(name)
			if iteration == 0 {
				original[name] = data
			} else if !bytes.Equal(data, original[name]) {
				t.Fatalf("%s changed on repeated generation", name)
			}
		}
	}
	var bundle struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	testcheck.NoError(t, json.Unmarshal(original["schema/schema.json"], &bundle))
	if len(bundle.Defs) != 3 || !sameJSON(bundle.Defs["Public"], []byte(`{"type":"string"}`)) {
		t.Fatalf("unexpected alias definitions: %v", bundle.Defs)
	}
	if !sameJSON(read("capability.json"), read("schema/capability.generated.json")) {
		t.Fatal("projection changed the published descriptor")
	}
	for name, data := range map[string][]byte{
		"consumer_test.go": []byte(`package consumer
const text Public = "kept"
var _ = ReadOutput{Head:text, Middle:text, Tail:text}
`),
		"consumer.ts": []byte(`import type {Public,ReadOutput} from "./methods.generated.js";
const text: Public = "kept";
const output: ReadOutput = {head:text,middle:text,tail:text};
// @ts-expect-error Every alias retains the canonical string shape.
const wrong: ReadOutput["middle"] = 42;
void [output,wrong];
`),
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), data, 0600))
	}
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go alias consumer: %s\n%v", output, err)
	}
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedReferenceSiblingsRetainTheirSchema(t *testing.T) {
	for _, sample := range []struct {
		name, sibling, value string
	}{
		{"constraint", "maxLength", `2`},
		{"annotation", "description", `"The public declaration owns this description."`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			alias, err := json.Marshal(map[string]jsontext.Value{"$ref": []byte(`"#/$defs/example.b"`), sample.sibling: []byte(sample.value)})
			testcheck.NoError(t, err)
			original, err := json.Marshal(map[string]any{
				"$defs": map[string]jsontext.Value{"example.A": alias, "example.b": []byte(`{"type":"string"}`)},
				"$ref":  "#/$defs/example.A",
			})
			testcheck.NoError(t, err)
			directory := t.TempDir()
			generateConsumer(t, directory, []projectionSample{{name: "read", schema: string(original), wire: `"ok"`}})
			bundle, err := os.ReadFile(filepath.Join(directory, "schema", "schema.json"))
			testcheck.NoError(t, err)
			var projected struct {
				Defs map[string]jsontext.Value `json:"$defs"`
			}
			testcheck.NoError(t, json.Unmarshal(bundle, &projected))
			var retained map[string]jsontext.Value
			testcheck.NoError(t, json.Unmarshal(projected.Defs["A"], &retained))
			var target struct {
				Type string `json:"type"`
			}
			testcheck.NoError(t, json.Unmarshal(projected.Defs["B"], &target))
			if string(retained["$ref"]) != `"#/$defs/B"` || string(retained[sample.sibling]) != sample.value || target.Type != "string" {
				t.Fatalf("reference sibling lost its independent schema: %s", bundle)
			}
			root, err := json.Marshal(map[string]any{"$defs": projected.Defs, "$ref": RefPrefix + "ReadOutput"})
			testcheck.NoError(t, err)
			before, err := framevalue.AdmitSchema(original)
			testcheck.NoError(t, err)
			after, err := framevalue.AdmitSchema(root)
			testcheck.NoError(t, err)
			for _, wire := range []string{`""`, `"ok"`, `"long"`, `42`, `false`, `null`} {
				if (before.Validate([]byte(wire)) == nil) != (after.Validate([]byte(wire)) == nil) {
					t.Fatalf("reference sibling changed admission for %s", wire)
				}
			}
			for name, source := range map[string]string{
				"consumer_test.go": "package consumer\nvar _ B = \"ok\"\n",
				"consumer.ts": `import type {ReadOutput} from "./methods.generated.js";
const value: ReadOutput = "ok";
// @ts-expect-error The reference still requires a string.
const wrong: ReadOutput = 42;
void [value,wrong];
`,
			} {
				testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(source), 0600))
			}
			command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated Go reference sibling consumer: %s\n%v", output, err)
			}
			runTypeScriptConsumer(t, directory)
		})
	}
}
