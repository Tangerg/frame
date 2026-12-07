package process

import (
	"reflect"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestShapeProjectionCannotChangeParserAdmission(t *testing.T) {
	raw := []byte(`{"id":"1","method":"hello","params":{}}`)
	_, err := parseEnvelope(raw)
	testcheck.NoError(t, err)
	expected := CurrentWireProfile()
	projection := CurrentWireProfile()
	projection.Shapes["request"].Required[0] = "changed"
	projection.Wire.Methods.Hello = "changed"
	projection.Wire.MaxFrameBytes = 1
	if _, err := parseEnvelope(raw); err != nil {
		t.Fatalf("projection changed live admission: %v", err)
	}
	if !reflect.DeepEqual(CurrentWireProfile(), expected) {
		t.Fatal("projection changed subsequent shape reads")
	}
}

func TestHandshakeIdentifiesNestedMemberTypes(t *testing.T) {
	type textMessage = struct {
		Values map[string]string `json:"values"`
	}
	type listMessage = struct {
		Values map[string][]string `json:"values"`
	}
	text := wireProfileFor[struct {
		Payload textMessage `json:"payload"`
	}]()
	list := wireProfileFor[struct {
		Payload listMessage `json:"payload"`
	}]()
	if !reflect.DeepEqual(text.Shapes, list.Shapes) {
		t.Fatal("fixture must preserve published member names")
	}
	if text.MessageSchema == list.MessageSchema || text.Protocol == list.Protocol {
		t.Fatal("hello admitted incompatible nested payload types")
	}
}
