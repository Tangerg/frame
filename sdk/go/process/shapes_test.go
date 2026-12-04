package process_test

import (
	json "encoding/json/v2"
	"os"
	"reflect"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/process"
)

func TestGeneratedWireProfileMatchesOwners(t *testing.T) {
	data, err := os.ReadFile("../../typescript/src/node/wire-profile.generated.json")
	testcheck.NoError(t, err)
	var generated process.WireProfile
	testcheck.NoError(t, json.Unmarshal(data, &generated, json.RejectUnknownMembers(true)))
	if !reflect.DeepEqual(generated, process.CurrentWireProfile()) {
		t.Fatal("wire profile projection is stale; run go generate ./scripts")
	}
}
