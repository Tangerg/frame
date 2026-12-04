// Package browserexample carries the TypeScript author example's Go-side assets
// for its application fixture, examples/cmd/authorhost.
package browserexample

import _ "embed"

//go:embed src/assets/hello.md
var sampleDocument string

func SampleDocument() string { return sampleDocument }
