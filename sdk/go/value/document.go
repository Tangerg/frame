package value

import (
	"bytes"
	"encoding/json/jsontext"
	"sync"
)

type documentDecoder struct {
	buffer bytes.Buffer
	jsontext.Decoder
}

var documentDecoders = sync.Pool{New: func() any { return new(documentDecoder) }}

func openDocument(raw []byte) *documentDecoder {
	document := documentDecoders.Get().(*documentDecoder)
	// jsontext parses a bytes.Buffer in place and copies from any other reader.
	document.buffer = *bytes.NewBuffer(raw)
	document.Reset(&document.buffer)
	return document
}

func (d *documentDecoder) close() {
	d.buffer = bytes.Buffer{}
	d.Reset(&d.buffer)
	documentDecoders.Put(d)
}
