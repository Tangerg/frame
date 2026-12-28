package main

//go:generate go run . -generate ../../examples/authoring/development/contracts.generated.ts
//go:generate node ../../node_modules/prettier/bin/prettier.cjs --write ../../examples/authoring/development/contracts.generated.ts

import (
	"bytes"
	jsonv1 "encoding/json"
	"fmt"
	"reflect"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/runtime/browser"
)

func writeDevelopmentWire(path string) error {
	var output bytes.Buffer
	if err := browser.WriteTypeScriptTypes(&output, reflect.TypeFor[bootstrap](), reflect.TypeFor[realmLocation](), reflect.TypeFor[realmRequest](), reflect.TypeFor[realmReply]()); err != nil {
		return err
	}
	methods, err := jsonv1.Marshal(struct {
		Prepare realmMethod `json:"prepare"`
		Query   realmMethod `json:"query"`
		Close   realmMethod `json:"close"`
	}{Prepare: prepareRealm, Query: queryRealm, Close: closeRealm})
	if err != nil {
		return err
	}
	fmt.Fprintf(&output, "\nexport const realmMethods = %s as const;\nexport const maximumRealmRequestBytes = %d;\nexport const maximumRealmReplyBytes = %d;\n", methods, maximumRealmRequestBytes, maximumRealmReplyBytes)
	return localfile.WriteGenerated(path, output.Bytes())
}
