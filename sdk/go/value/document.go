package value

import (
	"bytes"
	"encoding/json/jsontext"
	"sync"
)

// documentDecoder reads one caller-owned document in place. Every payload a
// boundary admits is scanned before it is decoded, so decoders are reused
// instead of allocated per document; close drops the document, so the pool
// never retains a payload.
type documentDecoder struct {
	buffer bytes.Buffer
	jsontext.Decoder
}

var documentDecoders = sync.Pool{New: func() any { return new(documentDecoder) }}

func openDocument(raw []byte) *documentDecoder {
	document := documentDecoders.Get().(*documentDecoder)
	// A bytes.Buffer is parsed in place instead of being copied.
	document.buffer = *bytes.NewBuffer(raw)
	document.Reset(&document.buffer)
	return document
}

func (d *documentDecoder) close() {
	d.buffer = bytes.Buffer{}
	d.Reset(&d.buffer)
	documentDecoders.Put(d)
}
