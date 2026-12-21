// Package remote authenticates an endpoint before handing its TLS connection
// to the Frame process conversation.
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
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// ErrUnauthorized identifies a certificate that passed chain verification but
// is not the client explicitly authorized to use this server.
var ErrUnauthorized = errors.New("remote: unauthorized client certificate")

// ServerConfig authorizes one exact client certificate after ordinary TLS chain
// validation. A self-reported unit or peer name grants no access.
type ServerConfig struct {
	Identity          tls.Certificate
	ClientCAs         *x509.CertPool
	ClientCertificate value.Digest
	HandshakeTimeout  time.Duration
}

type Server struct {
	tls              *tls.Config
	handshakeTimeout time.Duration
}

func NewServer(config ServerConfig) (*Server, error) {
	if config.ClientCAs == nil || config.ClientCertificate.Validate() != nil || config.HandshakeTimeout <= 0 {
		return nil, fmt.Errorf("%w: remote server requires trust, an approved client certificate and handshake timeout", frame.ErrInvalid)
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
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || value.Hash(state.PeerCertificates[0].Raw) != approved {
				return ErrUnauthorized
			}
			return nil
		},
	}}, nil
}

// Serve takes ownership of this accepted connection. Authentication completes
// before any unit callback. Each call owns a separate process.Unit Lifetime;
// returning joins its accepted handlers but does not stop the listener, another
// session, or business work owned outside that Lifetime.
func (s *Server) Serve(ctx context.Context, connection net.Conn, unit process.Unit) error {
	if lo.IsNil(connection) {
		return frame.ErrInvalid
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
