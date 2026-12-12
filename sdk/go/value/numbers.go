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

// Numbers keeps opaque numbers as their lexemes and lets machine integers
// consume equivalent decimal and exponent spellings without passing through
// floating point. Identifiers, schema bounds and protocol ids routinely exceed
// IEEE-754's exact range, and encoding/json/v2 decodes a number in an any as a
// float64. This is v2's documented remedy: an unmarshaler that pre-populates
// the interface with a precision-preserving type, which v1's UseNumber did.
func Numbers() json.Options {
	return json.WithUnmarshalers(json.JoinUnmarshalers(numberDecoders...))
}

// json.GetOption exposes the decoder list. Keep the internally cached set
// private so callers can replace their decoders independently.
var numberDecoding = Numbers()

// Register built-in integers directly to avoid boxing every destination
// through any. The final callback also handles defined integer types.
var numberDecoders = []*json.Unmarshalers{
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
	json.UnmarshalFromFunc(decodeInteger[any]),
}

func decodeNumber(decoder *jsontext.Decoder, target *any) error {
	if decoder.PeekKind() != '0' {
		// Read no token first: v2 treats an unsupported call that consumed input
		// as a mutation error rather than a decline.
		return errors.ErrUnsupported
	}
	var number jsonv1.Number
	if err := json.UnmarshalDecode(decoder, &number); err != nil {
		return err
	}
	*target = number
	return nil
}

func decodeInteger[T any](decoder *jsontext.Decoder, target T) error {
	value := reflect.ValueOf(target).Elem()
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
	default:
		return errors.ErrUnsupported
	}
	if decoder.PeekKind() != '0' || value.Type().PkgPath() != "" && decoderFor(value.Type()) != noCodec {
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

// integerBits checks the declared width before returning the two's complement
// representation. Shape validation needs the same check without a destination.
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

// maxIntegerDigits is the longest decimal spelling of any machine integer.
var maxIntegerDigits = len(strconv.FormatUint(math.MaxUint64, 10))

// Removing decimal zeroes before applying the exponent keeps exact integer
// conversion bounded by the machine representation, even for enormous exponents.
func integerDecimal(raw string) (string, error) {
	// JSON forbids leading zeroes, so a plain literal other than -0 is already
	// the decimal spelling strconv parses.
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
