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
	functionRefType  = 0x70
)

// Wazero validates the module. The profile bounds tables separately from
// linear memory and reserves all guest execution for the original query.
func (d *Driver) admitModuleSections(module []byte) error {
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
		body := sections[1+size : 1+size+int(length)]
		switch {
		case id == startSection:
			return fmt.Errorf("%w: wasm start section bypasses the guest entry", frame.ErrContractMismatch)
		case d.profile == Profile && (id == importSection || id == tableSection):
			return fmt.Errorf("%w: wasm transform forbids imports and tables", frame.ErrContractMismatch)
		case id == tableSection:
			if err := admitFunctionTable(body, d.tableElements); err != nil {
				return err
			}
		}
		sections = sections[1+size+int(length):]
	}
	return nil
}

func admitFunctionTable(table []byte, maximum uint32) error {
	count, width := binary.Uvarint(table)
	if width > 0 && count == 0 {
		return nil
	}
	if count != 1 || width < 1 || len(table[width:]) < 3 || table[width] != functionRefType {
		return fmt.Errorf("%w: wasi command admits at most one function table", frame.ErrContractMismatch)
	}
	initial, width := binary.Uvarint(table[width+2:])
	if width < 1 || width > binary.MaxVarintLen32 || initial > uint64(maximum) {
		return fmt.Errorf("%w: wasi command table elements", frame.ErrCapacity)
	}
	return nil
}
