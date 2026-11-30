// Package remote authenticates an endpoint before handing its TLS connection
// to the Frame process conversation.
package remote

import (
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
)

// ErrUnauthorized identifies a certificate that passed chain verification but
// is not the client explicitly authorized to use this server.
var ErrUnauthorized = errors.New("remote: unauthorized client certificate")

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
	identity, err := captureIdentity(c.Identity)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: c.ServerName, RootCAs: c.RootCAs.Clone(), Certificates: []tls.Certificate{identity}}, nil
}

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
	identity, err := captureIdentity(config.Identity)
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
	if value.IsNil(connection) {
		return frame.ErrInvalid
	}
	if s == nil || s.tls == nil || value.IsNil(ctx) {
		return errors.Join(frame.ErrInvalid, connection.Close())
	}
	secured := channel{tls.Server(connection, s.tls)}
	handshake, stop := context.WithTimeout(ctx, s.handshakeTimeout)
	err := secured.HandshakeContext(handshake)
	stop()
	if err != nil {
		return errors.Join(fmt.Errorf("remote: authenticate client: %w", err), secured.Close())
	}
	return process.Serve(ctx, secured, unit)
}

type channel struct{ *tls.Conn }

func (c channel) Close() error {
	// TLS close-notify would wait for an independently owned peer. A cancelled
	// TLS handshake may already have closed this socket.
	err := c.NetConn().Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func captureIdentity(identity tls.Certificate) (tls.Certificate, error) {
	signer, ok := identity.PrivateKey.(crypto.Signer)
	if len(identity.Certificate) == 0 || !ok || value.IsNil(signer) {
		return tls.Certificate{}, fmt.Errorf("%w: remote identity requires a certificate and signer", frame.ErrInvalid)
	}
	identity.Certificate = slices.Clone(identity.Certificate)
	for index, cert := range identity.Certificate {
		identity.Certificate[index] = bytes.Clone(cert)
	}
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
	identity.SignedCertificateTimestamps = slices.Clone(identity.SignedCertificateTimestamps)
	for index, timestamp := range identity.SignedCertificateTimestamps {
		identity.SignedCertificateTimestamps[index] = bytes.Clone(timestamp)
	}
	return identity, nil
}
