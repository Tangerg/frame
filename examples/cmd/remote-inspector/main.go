package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	jsonv1 "encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	remoteauthor "github.com/Tangerg/frame/examples/authoring/remote"
	"github.com/Tangerg/frame/runtime/remote"
	remotesdk "github.com/Tangerg/frame/sdk/go/remote"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "client", "server or client")
	address := flag.String("address", "127.0.0.1:9443", "TCP address")
	cert := flag.String("cert", "", "PEM certificate of this side")
	key := flag.String("key", "", "PEM private key of this side")
	ca := flag.String("ca", "", "PEM certificates of the authorities that you trust")
	allowed := flag.String("allowed-client", "", "server: PEM certificate of the only client that can connect")
	handshakeTimeout := flag.Duration("handshake-timeout", 10*time.Second, "server: time limit for the TLS handshake")
	name := flag.String("server-name", "worker.local", "client: DNS name in the certificate of the server")
	input := flag.String("input", "", "client: UTF-8 text file, at most 64 KiB")
	label := flag.String("label", "local-workspace", "client: label that the plugin gets from the Host")
	flag.Parse()
	identity, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		return err
	}
	caPEM, err := os.ReadFile(*ca)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return fmt.Errorf("%s has no CA certificate", *ca)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch *mode {
	case "server":
		clientPEM, err := os.ReadFile(*allowed)
		if err != nil {
			return err
		}
		block, _ := pem.Decode(clientPEM)
		if block == nil || block.Type != "CERTIFICATE" {
			return fmt.Errorf("%s has no certificate", *allowed)
		}
		client, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return err
		}
		server, err := remotesdk.NewServer(remotesdk.ServerConfig{Identity: identity, ClientCAs: roots, ClientCertificate: framevalue.Hash(client.Raw), HandshakeTimeout: *handshakeTimeout})
		if err != nil {
			return err
		}
		return serve(ctx, *address, server)
	case "client":
		return inspect(ctx, *address, remote.ClientTLS{ServerName: *name, RootCAs: roots, Identity: identity}, *label, *input)
	default:
		return errors.New("-mode is server or client")
	}
}

func serve(ctx context.Context, address string, server *remotesdk.Server) error {
	contracts, err := remoteauthor.NewContracts()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	fmt.Fprintln(os.Stderr, "listening on", listener.Addr())
	for {
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := server.Serve(ctx, connection, contracts.Unit()); err != nil {
			fmt.Fprintln(os.Stderr, "connection ended:", err)
		}
	}
}

func inspect(ctx context.Context, address string, credentials remote.ClientTLS, label, path string) (err error) {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	const maxTextBytes = 64 << 10
	input, err := io.ReadAll(io.LimitReader(file, maxTextBytes+1))
	if err != nil {
		return err
	}
	if len(input) > maxTextBytes {
		return fmt.Errorf("%s has more than %d bytes", path, maxTextBytes)
	}
	client, err := remoteauthor.Open(ctx, address, credentials, label)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close(context.Background())) }()
	report, err := client.Inspect(ctx, string(input))
	if err != nil {
		return err
	}
	return jsonv1.NewEncoder(os.Stdout).Encode(report)
}
