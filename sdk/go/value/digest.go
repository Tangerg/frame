package value

import (
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"regexp"
	"strings"
)

var ErrInvalidDigest = errors.New("value: not a SHA-256 digest in lowercase hexadecimal")

// Digest is a SHA-256 value in lowercase hexadecimal. The zero value means no
// digest and encodes as empty text.
type Digest struct{ text string }

const digestHexBytes = 2 * sha256.Size

var digestExpression = regexp.MustCompile(fmt.Sprintf(`^[0-9a-f]{%d}$`, digestHexBytes))

func DigestPattern() string { return digestExpression.String() }

func ParseDigest(value string) (Digest, error) {
	if !digestExpression.MatchString(value) {
		return Digest{}, fmt.Errorf("%w: %.80q", ErrInvalidDigest, value)
	}
	return Digest{text: value}, nil
}

func Hash(value []byte) Digest { return digestOf(sha256.Sum256(value)) }

type Digester struct{ hash hash.Hash }

func NewDigester() *Digester { return &Digester{hash: sha256.New()} }

func (d *Digester) Write(chunk []byte) (int, error) { return d.hash.Write(chunk) }

func (d *Digester) Digest() Digest { return digestOf([sha256.Size]byte(d.hash.Sum(nil))) }

func digestOf(sum [sha256.Size]byte) Digest { return Digest{text: hex.EncodeToString(sum[:])} }

func (d Digest) String() string { return d.text }
func (d Digest) IsZero() bool   { return d.text == "" }

func (d Digest) Compare(other Digest) int { return strings.Compare(d.text, other.text) }

func (d Digest) Validate() error {
	if d.IsZero() {
		return fmt.Errorf("%w: it is empty", ErrInvalidDigest)
	}
	return nil
}

func (d Digest) MarshalText() ([]byte, error) { return []byte(d.text), nil }

func (d *Digest) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*d = Digest{}
		return nil
	}
	parsed, err := ParseDigest(string(text))
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

func (d Digest) Value() (driver.Value, error) { return d.text, nil }

func (d *Digest) Scan(source any) error {
	switch value := source.(type) {
	case string:
		return d.UnmarshalText([]byte(value))
	case []byte:
		return d.UnmarshalText(value)
	default:
		return fmt.Errorf("%w: the column has the type %T", ErrInvalidDigest, source)
	}
}

type digestModel string

func (digestModel) JSONSchemaPattern() string { return DigestPattern() }

func (Digest) JSONSchemaModel() any { return digestModel("") }
