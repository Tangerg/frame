package wasm

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
)

const (
	coreModuleHeader = "\x00asm\x01\x00\x00\x00"
	tableSection     = 4
	startSection     = 8
	functionRefType  = 0x70
)

func (d *Driver) admitModuleSections(module []byte) error {
	sections, ok := bytes.CutPrefix(module, []byte(coreModuleHeader))
	if !ok {
		return fmt.Errorf("%w: the module is not a WebAssembly core module", frame.ErrContractMismatch)
	}
	for len(sections) > 0 {
		id := sections[0]
		length, size := binary.Uvarint(sections[1:])
		if size < 1 || size > binary.MaxVarintLen32 || length > uint64(len(sections)-1-size) {
			return fmt.Errorf("%w: the module has a section of an invalid size", frame.ErrContractMismatch)
		}
		body := sections[1+size : 1+size+int(length)]
		switch id {
		case startSection:
			return fmt.Errorf("%w: the module has a start section, which would run before every call", frame.ErrContractMismatch)
		case tableSection:
			if err := d.admitFunctionTable(body); err != nil {
				return err
			}
		}
		sections = sections[1+size+int(length):]
	}
	return nil
}

func (d *Driver) admitFunctionTable(table []byte) error {
	count, width := binary.Uvarint(table)
	if width > 0 && count == 0 {
		return nil
	}
	if d.abi.maxTableElements == 0 {
		return fmt.Errorf("%w: the module has a table, which the profile %s does not allow", frame.ErrContractMismatch, d.abi.profile)
	}
	if count != 1 || width < 1 || len(table[width:]) < 3 || table[width] != functionRefType {
		return fmt.Errorf("%w: the profile %s allows only one table, of functions", frame.ErrContractMismatch, d.abi.profile)
	}
	initial, width := binary.Uvarint(table[width+2:])
	if width < 1 || width > binary.MaxVarintLen32 || initial > uint64(d.abi.maxTableElements) {
		return fmt.Errorf("%w: the function table of the module exceeds TableElements, which is %d", frame.ErrCapacity, d.abi.maxTableElements)
	}
	return nil
}
