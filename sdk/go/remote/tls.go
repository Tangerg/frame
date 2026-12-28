// Package remote serves a unit to one approved client over mutual TLS.
package remote

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/Tangerg/frame/internal/mtls"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// ErrUnauthorized means that a trusted certificate is not the approved
// client's.
var ErrUnauthorized = errors.New("remote: the client certificate is not the approved one")

// ServerConfig approves exactly one client certificate. ClientCAs must also
// verify it.
type ServerConfig struct {
	Identity          tls.Certificate
	ClientCAs         *x509.CertPool
	ClientCertificate framevalue.Digest
	HandshakeTimeout  time.Duration
}

type Server struct {
	tls              *tls.Config
	handshakeTimeout time.Duration
}

func NewServer(config ServerConfig) (*Server, error) {
	if config.ClientCAs == nil || config.ClientCertificate.Validate() != nil || config.HandshakeTimeout <= 0 {
		return nil, fmt.Errorf("%w: a remote server needs ClientCAs, the digest of the approved ClientCertificate and a positive HandshakeTimeout", frame.ErrInvalid)
	}
	identity, err := mtls.CaptureIdentity(config.Identity)
	if err != nil {
		return nil, err
	}
	approved := config.ClientCertificate
	return &Server{handshakeTimeout: config.HandshakeTimeout, tls: &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{identity},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: config.ClientCAs.Clone(),
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || framevalue.Hash(state.PeerCertificates[0].Raw) != approved {
				return ErrUnauthorized
			}
			return nil
		},
	}}, nil
}

// Serve owns connection. It authenticates the client before any unit callback
// runs, and returns after every handler of this connection has finished.
func (s *Server) Serve(ctx context.Context, connection net.Conn, unit process.Unit) error {
	if lo.IsNil(connection) {
		return fmt.Errorf("%w: the connection is nil", frame.ErrInvalid)
	}
	secured := mtls.Channel{Conn: tls.Server(connection, s.tls)}
	handshake, stop := context.WithTimeout(ctx, s.handshakeTimeout)
	err := secured.HandshakeContext(handshake)
	stop()
	if err != nil {
		return errors.Join(fmt.Errorf("remote: authenticate client: %w", err), secured.Close())
	}
	return process.Serve(ctx, secured, unit)
}
