package frame_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestGeneratedRuntimeProfileMatchesOwner(t *testing.T) {
	data, err := os.ReadFile("../typescript/src/node/profile.generated.json")
	testcheck.NoError(t, err)
	var generated frame.PortableProfile
	testcheck.NoError(t, json.Unmarshal(data, &generated))
	if !reflect.DeepEqual(generated, frame.CurrentPortableProfile()) {
		t.Fatal("runtime profile projection is stale; run go generate ./scripts")
	}
}
