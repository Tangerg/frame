package wasm

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/Tangerg/frame"
)

const (
	coreModuleHeader = "\x00asm\x01\x00\x00\x00"
	importSection    = 2
	tableSection     = 4
	startSection     = 8
)

// Imports would add capabilities, tables escape the linear-memory limit, and
// a start section would introduce guest execution before the query's sole entry.
// Wazero owns validation of the admitted module.
func admitModuleSections(module []byte) error {
	sections, ok := bytes.CutPrefix(module, []byte(coreModuleHeader))
	if !ok {
		return fmt.Errorf("%w: wasm core module header", frame.ErrContractMismatch)
	}
	for len(sections) > 0 {
		id := sections[0]
		length, size := binary.Uvarint(sections[1:])
		if size < 1 || size > binary.MaxVarintLen32 || length > uint64(len(sections)-1-size) {
			return fmt.Errorf("%w: wasm section size", frame.ErrContractMismatch)
		}
		switch id {
		case importSection, tableSection, startSection:
			return fmt.Errorf("%w: wasm transform forbids import, table and start sections", frame.ErrContractMismatch)
		}
		sections = sections[1+size+int(length):]
	}
	return nil
}
