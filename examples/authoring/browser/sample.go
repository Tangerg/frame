package browserexample

import _ "embed"

//go:embed src/assets/hello.md
var sampleDocument string

func SampleDocument() string { return sampleDocument }
