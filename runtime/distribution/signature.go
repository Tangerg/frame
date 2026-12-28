package distribution

import (
	"crypto/ed25519"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const archiveSignatureDomain = frame.ProtocolNamespace + "archive-signature/1\x00"

func SignArchiveDigest(digest framevalue.Digest, key ed25519.PrivateKey) ([]byte, error) {
	if digest.IsZero() || len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: signing needs the digest of an archive and an Ed25519 private key", frame.ErrInvalid)
	}
	return ed25519.Sign(key, []byte(archiveSignatureDomain+digest.String())), nil
}

// VerifyArchiveSignature needs the publisher's key from a source that the
// application trusts, never from the archive itself.
func VerifyArchiveSignature(digest framevalue.Digest, key ed25519.PublicKey, signature []byte) error {
	if digest.IsZero() || len(key) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: a signature check needs the digest of an archive and an Ed25519 public key", frame.ErrInvalid)
	}
	if !ed25519.Verify(key, []byte(archiveSignatureDomain+digest.String()), signature) {
		return fmt.Errorf("%w: the signature is not the publisher's signature of this archive", ErrUntrusted)
	}
	return nil
}
