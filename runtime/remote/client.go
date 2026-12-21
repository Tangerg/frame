package remote

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"

	"github.com/Tangerg/frame/internal/mtls"
	"github.com/Tangerg/frame/sdk/go"
)

// ClientTLS binds the target DNS identity to an explicit trust store. Identity
// supplies mutual authentication; its private signer must remain immutable.
type ClientTLS struct {
	ServerName string
	RootCAs    *x509.CertPool
	Identity   tls.Certificate
}

func (c ClientTLS) capture() (*tls.Config, error) {
	if c.ServerName == "" || c.RootCAs == nil {
		return nil, fmt.Errorf("%w: remote client requires a server name and trust store", frame.ErrInvalid)
	}
	identity, err := mtls.CaptureIdentity(c.Identity)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: c.ServerName, RootCAs: c.RootCAs.Clone(), Certificates: []tls.Certificate{identity}}, nil
}
