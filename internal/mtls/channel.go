// Package mtls captures endpoint identities and closes authenticated streams.
package mtls

import (
	"bytes"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type Channel struct{ *tls.Conn }

func (c Channel) Close() error {
	// TLS close-notify would wait for an independently owned peer. A cancelled
	// TLS handshake may already have closed this socket.
	err := c.NetConn().Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func CaptureIdentity(identity tls.Certificate) (tls.Certificate, error) {
	signer, ok := identity.PrivateKey.(crypto.Signer)
	if len(identity.Certificate) == 0 || !ok || lo.IsNil(signer) {
		return tls.Certificate{}, fmt.Errorf("%w: remote identity requires a certificate and signer", frame.ErrInvalid)
	}
	identity.Certificate = lo.Map(identity.Certificate, cloneBytes)
	leaf, err := x509.ParseCertificate(identity.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%w: remote certificate: %w", frame.ErrInvalid, err)
	}
	public, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%w: remote public key: %w", frame.ErrInvalid, err)
	}
	if !bytes.Equal(public, leaf.RawSubjectPublicKeyInfo) {
		return tls.Certificate{}, fmt.Errorf("%w: remote certificate does not match its signer", frame.ErrInvalid)
	}
	identity.Leaf = leaf
	identity.SupportedSignatureAlgorithms = slices.Clone(identity.SupportedSignatureAlgorithms)
	identity.OCSPStaple = bytes.Clone(identity.OCSPStaple)
	identity.SignedCertificateTimestamps = lo.Map(identity.SignedCertificateTimestamps, cloneBytes)
	return identity, nil
}

func cloneBytes(value []byte, _ int) []byte { return bytes.Clone(value) }
