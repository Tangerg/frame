package value

import (
	"errors"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestParseDigestAdmitsOnlyCanonicalSHA256(t *testing.T) {
	valid := strings.Repeat("0123456789abcdef", 4)
	digest, err := ParseDigest(valid)
	if err != nil || digest.String() != valid || digest.Validate() != nil {
		t.Fatalf("ParseDigest(valid) = %q, %v", digest, err)
	}
	for _, text := range []string{"", strings.ToUpper(valid), valid[:63], valid + "0", strings.Repeat("g", 64)} {
		if _, err := ParseDigest(text); !errors.Is(err, ErrInvalidDigest) {
			t.Errorf("ParseDigest(%q) error = %v", text, err)
		}
	}
	if !errors.Is(Digest{}.Validate(), ErrInvalidDigest) {
		t.Fatal("zero digest validated")
	}
}

func TestDigesterMatchesTheSHA256OfItsCompleteInput(t *testing.T) {
	digester := NewDigester()
	for _, chunk := range []string{"release ", "", "manifest"} {
		if _, err := digester.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	want, err := ParseDigest("e9f7359e3fad0ccdab66e940bc938312b0393330c5467fb52c6c3859c6f01879")
	testcheck.NoError(t, err)
	if got := digester.Digest(); got != want || Hash([]byte("release manifest")) != want {
		t.Fatalf("streamed digest = %s, want %s", got, want)
	}
}

func TestDigestTextEncodingRoundTripsWithoutRepair(t *testing.T) {
	digest := Hash([]byte("release"))
	text, err := digest.MarshalText()
	testcheck.NoError(t, err)
	var decoded Digest
	if err := decoded.UnmarshalText(text); err != nil || decoded != digest {
		t.Fatalf("round trip = %q, %v", decoded, err)
	}
	if err := decoded.UnmarshalText([]byte(strings.ToUpper(digest.String()))); err == nil {
		t.Fatal("noncanonical digest text decoded")
	}
}

func TestDigestSQLEncodingRoundTripsThroughParsing(t *testing.T) {
	digest := Hash([]byte("release"))
	stored, err := digest.Value()
	testcheck.NoError(t, err)
	var scanned Digest
	if err := scanned.Scan(stored); err != nil || scanned != digest {
		t.Fatalf("scan = %q, %v", scanned, err)
	}
	if err := scanned.Scan([]byte("not a digest")); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("scan(noncanonical) error = %v", err)
	}
}
