package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// Numbers makes encoding/json/v2 keep a number in an any as a json.Number
// instead of a float64, and lets an integer accept an equivalent decimal or
// exponent spelling.
func Numbers() json.Options {
	return json.WithUnmarshalers(json.JoinUnmarshalers(builtinDecoders, json.UnmarshalFromFunc(decodeDefinedNumber)))
}

var dynamicNumbers = Numbers()
var builtinNumbers = json.WithUnmarshalers(builtinDecoders)

var builtinDecoders = json.JoinUnmarshalers(
	json.UnmarshalFromFunc(decodeNumber),
	json.UnmarshalFromFunc(decodeInteger[*int]),
	json.UnmarshalFromFunc(decodeInteger[*int8]),
	json.UnmarshalFromFunc(decodeInteger[*int16]),
	json.UnmarshalFromFunc(decodeInteger[*int32]),
	json.UnmarshalFromFunc(decodeInteger[*int64]),
	json.UnmarshalFromFunc(decodeInteger[*uint]),
	json.UnmarshalFromFunc(decodeInteger[*uint8]),
	json.UnmarshalFromFunc(decodeInteger[*uint16]),
	json.UnmarshalFromFunc(decodeInteger[*uint32]),
	json.UnmarshalFromFunc(decodeInteger[*uint64]),
)

func needsDynamicNumbers(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return reflect.PointerTo(t).Implements(reflect.TypeFor[json.UnmarshalerFrom]()) ||
		t.PkgPath() != "" && (t.Kind() == reflect.Interface || machineInteger(t))
}

func machineInteger(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

func decodeDefinedNumber(decoder *jsontext.Decoder, target any) error {
	value := reflect.ValueOf(target).Elem()
	t := value.Type()
	if t.Kind() == reflect.Interface && t.NumMethod() == 0 {
		var number any
		if err := decodeNumber(decoder, &number); err != nil {
			return err
		}
		value.Set(reflect.ValueOf(number))
		return nil
	}
	if !machineInteger(t) || decoderFor(t) != noCodec {
		return errors.ErrUnsupported
	}
	return decodeInteger(decoder, target)
}

func decodeNumber(decoder *jsontext.Decoder, target *any) error {
	if decoder.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	raw, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	*target = jsonv1.Number(raw)
	return nil
}

func decodeInteger[T any](decoder *jsontext.Decoder, target T) error {
	value := reflect.ValueOf(target).Elem()
	if decoder.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	raw, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	bits, err := integerBits(value.Type(), string(raw))
	if err != nil {
		return err
	}
	if value.CanInt() {
		value.SetInt(int64(bits))
	} else {
		value.SetUint(bits)
	}
	return nil
}

func integerBits(model reflect.Type, raw string) (uint64, error) {
	integer, err := integerDecimal(raw)
	if err != nil {
		return 0, err
	}
	if reflect.Zero(model).CanInt() {
		signed, err := strconv.ParseInt(integer, 10, model.Bits())
		if err != nil {
			return 0, fmt.Errorf("value: integer is outside %s: %w", model, err)
		}
		return uint64(signed), nil
	}
	unsigned, err := strconv.ParseUint(integer, 10, model.Bits())
	if err != nil {
		return 0, fmt.Errorf("value: integer is outside %s: %w", model, err)
	}
	return unsigned, nil
}

var maxIntegerDigits = len(strconv.FormatUint(math.MaxUint64, 10))

func integerDecimal(raw string) (string, error) {
	if !strings.ContainsAny(raw, ".eE") && raw != "-0" {
		return raw, nil
	}
	coefficient, exponentText := raw, ""
	if index := strings.IndexAny(raw, "eE"); index >= 0 {
		coefficient, exponentText = raw[:index], raw[index+1:]
	}
	negative := strings.HasPrefix(coefficient, "-")
	coefficient = strings.TrimPrefix(coefficient, "-")
	whole, fraction, _ := strings.Cut(coefficient, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0", nil
	}
	significant := strings.TrimRight(digits, "0")
	if len(significant) > maxIntegerDigits {
		return "", errors.New("value: integer exceeds machine precision")
	}
	var exponent int64
	if exponentText != "" {
		var err error
		exponent, err = strconv.ParseInt(exponentText, 10, 64)
		if err != nil {
			return "", errors.New("value: exponent cannot produce a machine integer")
		}
	}
	integerExponent := int64(len(fraction) - (len(digits) - len(significant)))
	if exponent < integerExponent || uint64(exponent)-uint64(integerExponent) > uint64(maxIntegerDigits-len(significant)) {
		return "", errors.New("value: integer is fractional or exceeds machine precision")
	}
	integer := significant + strings.Repeat("0", int(uint64(exponent)-uint64(integerExponent)))
	if negative {
		integer = "-" + integer
	}
	return integer, nil
}
