package distribution

import (
	"crypto/ed25519"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

const archiveSignatureDomain = frame.ProtocolNamespace + "archive-signature/1\x00"

func SignArchiveDigest(digest value.Digest, key ed25519.PrivateKey) ([]byte, error) {
	if digest.Validate() != nil || len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: archive digest and ed25519 signing key are required", frame.ErrInvalid)
	}
	return ed25519.Sign(key, []byte(archiveSignatureDomain+digest.String())), nil
}

// VerifyArchiveSignature needs the publisher's key from a source that the
// application trusts, never from the archive itself.
func VerifyArchiveSignature(digest value.Digest, key ed25519.PublicKey, signature []byte) error {
	if digest.Validate() != nil || len(key) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: archive digest and ed25519 verification key are required", frame.ErrInvalid)
	}
	if !ed25519.Verify(key, []byte(archiveSignatureDomain+digest.String()), signature) {
		return fmt.Errorf("%w: archive publisher signature", ErrUntrusted)
	}
	return nil
}
