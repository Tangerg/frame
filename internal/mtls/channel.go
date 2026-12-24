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
	// tls.Conn.Close would wait for the peer to take an alert. A cancelled
	// handshake has already closed the socket.
	err := c.NetConn().Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func CaptureIdentity(identity tls.Certificate) (tls.Certificate, error) {
	signer, ok := identity.PrivateKey.(crypto.Signer)
	if len(identity.Certificate) == 0 || !ok || lo.IsNil(signer) {
		return tls.Certificate{}, fmt.Errorf("%w: the TLS identity needs a certificate and a private key that can sign", frame.ErrInvalid)
	}
	identity.Certificate = lo.Map(identity.Certificate, cloneBytes)
	leaf, err := x509.ParseCertificate(identity.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%w: the certificate of the TLS identity: %w", frame.ErrInvalid, err)
	}
	public, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%w: the private key of the TLS identity: %w", frame.ErrInvalid, err)
	}
	if !bytes.Equal(public, leaf.RawSubjectPublicKeyInfo) {
		return tls.Certificate{}, fmt.Errorf("%w: the certificate and the private key of the TLS identity do not belong together", frame.ErrInvalid)
	}
	identity.Leaf = leaf
	identity.SupportedSignatureAlgorithms = slices.Clone(identity.SupportedSignatureAlgorithms)
	identity.OCSPStaple = bytes.Clone(identity.OCSPStaple)
	identity.SignedCertificateTimestamps = lo.Map(identity.SignedCertificateTimestamps, cloneBytes)
	return identity, nil
}

func cloneBytes(value []byte, _ int) []byte { return bytes.Clone(value) }
