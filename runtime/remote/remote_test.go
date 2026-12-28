package remote_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	remoteauthor "github.com/Tangerg/frame/examples/authoring/remote"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/remote"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	remotesdk "github.com/Tangerg/frame/sdk/go/remote"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

func waitContext(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type certificates struct {
	roots                     *x509.CertPool
	server, client, different tls.Certificate
}

func makeCertificates(t testing.TB) certificates {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	testcheck.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "remote acceptance CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, public, key)
	testcheck.NoError(t, err)
	issuer, err := x509.ParseCertificate(der)
	testcheck.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(issuer)
	leaf := func(serial int64, usage x509.ExtKeyUsage) tls.Certificate {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		testcheck.NoError(t, err)
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{"worker.test"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		encoded, err := x509.CreateCertificate(rand.Reader, cert, issuer, public, key)
		testcheck.NoError(t, err)
		return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: private}
	}
	return certificates{roots: roots, server: leaf(2, x509.ExtKeyUsageServerAuth), client: leaf(3, x509.ExtKeyUsageClientAuth), different: leaf(4, x509.ExtKeyUsageClientAuth)}
}

func (c certificates) clientTLS() remote.ClientTLS {
	return remote.ClientTLS{ServerName: "worker.test", RootCAs: c.roots, Identity: c.client}
}

func (c certificates) serverAdapter(t testing.TB) *remotesdk.Server {
	t.Helper()
	server, err := remotesdk.NewServer(remotesdk.ServerConfig{Identity: c.server, ClientCAs: c.roots, ClientCertificate: framevalue.Hash(c.client.Certificate[0]), HandshakeTimeout: 5 * time.Second})
	testcheck.NoError(t, err)
	return server
}

type contracts struct {
	query   frame.TypedMethod[string, string]
	command frame.TypedMethod[string, string]
	api     frame.Capability
	ref     frame.Contract[frame.Service]
}

func makeContracts(t testing.TB) contracts {
	t.Helper()
	query, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	command, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "write", Kind: frame.Command})
	testcheck.NoError(t, err)
	api, err := frame.NewCapability("test.remote", query.Method(), command.Method())
	testcheck.NoError(t, err)
	ref, err := frame.NewPortableContract[frame.Service]("1", api)
	testcheck.NoError(t, err)
	return contracts{query: query, command: command, api: api, ref: ref}
}

func (c contracts) implement(handler frame.Handler) (frame.Service, error) {
	return frame.Implement(c.api, c.query.Method().Handle(handler), c.command.Method().Handle(handler))
}

func (c contracts) unit(prepare func(context.Context, process.Setup) (process.Prepared, error)) process.Unit {
	return process.Unit{ID: "worker", Imports: map[string]frame.Capability{"host": c.api}, Exports: map[string]frame.Capability{"remote": c.api}, Prepare: prepare}
}

type accepted struct {
	channel net.Conn
	done    chan error
}

type listener struct {
	address  string
	sessions chan accepted
	count    atomic.Int32
}

func listen(t testing.TB, serve func(context.Context, net.Conn) error) *listener {
	t.Helper()
	network, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	result := &listener{address: network.Addr().String(), sessions: make(chan accepted, 16)}
	var workers sync.WaitGroup
	workers.Go(func() {
		for {
			channel, err := network.Accept()
			if err != nil {
				return
			}
			session := accepted{channel: channel, done: make(chan error, 1)}
			result.count.Add(1)
			result.sessions <- session
			workers.Go(func() { session.done <- serve(ctx, channel) })
		}
	})
	t.Cleanup(func() {
		stop()
		_ = network.Close()
		done := make(chan struct{})
		go func() { workers.Wait(); close(done) }()
		select {
		case <-done:
		case <-waitContext(t).Done():
			t.Error("original server sessions did not join")
		}
	})
	return result
}

type application struct {
	host   framehost.Host
	gate   framehost.Admission
	scope  framehost.ScopeGrant
	owner  frame.Lifetime
	target frame.UnitRef
	export frame.ExportRef
}

const prepareTimeout = 5 * time.Second

func newApplication(t testing.TB, c contracts, address string, client remote.ClientTLS, timeout time.Duration, handler frame.Handler) application {
	t.Helper()
	gate := framehost.NewAdmission()
	h, err := framehost.New(context.Background(), framehost.Config{Authority: gate})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		_, err := owner.Close(waitContext(t))
		testcheck.Check(t, err)
		_, err = h.Close(waitContext(t))
		testcheck.Check(t, err)
	})
	testcheck.NoError(t, h.Register(c.ref))
	service, err := c.implement(handler)
	testcheck.NoError(t, err)
	hostPlugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("test host")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "native", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "host", Contract: c.ref.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Export("host", c.ref).Value(service)}, nil
	}}}})
	testcheck.NoError(t, err)
	_, err = h.Install(waitContext(t), framehost.InstallationConfig{ID: "host", Plugin: hostPlugin, Enabled: true})
	testcheck.NoError(t, err)
	provider := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: "host", Release: hostPlugin.Revision()}, UnitID: "native"}.Export("host", c.ref.Ref())
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("test remote")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: "worker", Profile: remote.Profile, Imports: []frame.ImportDeclaration{{Slot: "host", Contract: c.ref.Ref(), Fixed: []frame.ExportRef{provider}}}, Exports: []frame.ExportDeclaration{{Name: "remote", Contract: c.ref.Ref()}},
	}}}})
	testcheck.NoError(t, err)
	target := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: "worker", Release: plugin.Revision()}, UnitID: "worker"}
	driver, err := remote.New(remote.Config{Targets: []remote.Target{{Unit: target, Address: address, TLS: client}}, MaxFrameBytes: 1 << 20, PrepareTimeout: timeout})
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.RegisterDriver(driver))
	_, err = h.Install(waitContext(t), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	scope, err := gate.OpenScope(waitContext(t), "approved-client")
	testcheck.NoError(t, err)
	return application{h, gate, scope, owner, target, target.Export("remote", c.ref.Ref())}
}

func (a application) acquire(t testing.TB) framehost.Use {
	t.Helper()
	use, err := a.prepare(waitContext(t))
	testcheck.NoError(t, err)
	return use
}

func (a application) prepare(ctx context.Context) (framehost.Use, error) {
	plan, err := a.host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{a.export}})
	if err != nil {
		return framehost.Use{}, err
	}
	return a.host.Acquire(ctx, plan, framehost.UseConfig{Owner: a.owner, Scope: a.scope})
}

func echo(_ context.Context, call frame.Invocation) (framevalue.JSON, error) {
	return call.Input(), nil
}

func TestAuthenticatedConnectionCarriesBoundedCallsBothWays(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server := certs.serverAdapter(t)
	var prepared, reverse atomic.Int32
	unit := c.unit(func(_ context.Context, setup process.Setup) (process.Prepared, error) {
		prepared.Add(1)
		if len(setup.Imports["host"]) != 1 || setup.Imports["host"][0].Source.InstallationID != "host" {
			return process.Prepared{}, frame.ErrContractMismatch
		}
		host := setup.Imports["host"][0].Service
		return process.Prepared{Exports: map[string]frame.Service{"remote": host}, Activate: func(ctx context.Context) error {
			_, err := c.query.Query(ctx, host, "activating")
			return err
		}}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, func(ctx context.Context, call frame.Invocation) (framevalue.JSON, error) {
		reverse.Add(1)
		return echo(ctx, call)
	})
	use := app.acquire(t)
	for _, input := range []string{strings.Repeat("x", 768<<10), "small after large"} {
		testcheck.NoError(t, framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
			output, err := c.query.Query(ctx, service, input)
			if err == nil && output != input {
				return errors.New("duplex result changed")
			}
			return err
		}))
	}
	testcheck.NoError(t, framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
		_, err := c.query.Query(ctx, service, strings.Repeat("x", 1<<20))
		var problem *wire.Problem
		if !errors.As(err, &problem) || problem.Code != "capacity" || errors.Is(err, frame.ErrOutcomeUnknown) {
			return errors.New("oversized request was not refused before dispatch")
		}
		return nil
	}))
	if prepared.Load() != 1 || reverse.Load() != 3 || network.count.Load() != 1 {
		t.Fatalf("unexpected execution: preparations=%d reverse=%d connections=%d", prepared.Load(), reverse.Load(), network.count.Load())
	}
}

func TestAuthenticationAndScopeRefusalsNeverPrepareTheUnit(t *testing.T) {
	for _, name := range []string{"server-name", "untrusted-server", "client-certificate", "untrusted-client", "scope", "unit-declaration"} {
		t.Run(name, func(t *testing.T) {
			certs, c := makeCertificates(t), makeContracts(t)
			server := certs.serverAdapter(t)
			var preparations atomic.Int32
			unit := c.unit(func(context.Context, process.Setup) (process.Prepared, error) {
				preparations.Add(1)
				service, err := c.implement(echo)
				return process.Prepared{Exports: map[string]frame.Service{"remote": service}}, err
			})
			client := certs.clientTLS()
			switch name {
			case "server-name":
				client.ServerName = "different.test"
			case "untrusted-server":
				client.RootCAs = makeCertificates(t).roots
			case "client-certificate":
				client.Identity = certs.different
			case "untrusted-client":
				client.Identity = makeCertificates(t).client
			case "unit-declaration":
				unit.ID = "another-unit"
			}
			network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
			app := newApplication(t, c, network.address, client, prepareTimeout, echo)
			if name == "scope" {
				app.gate.FenceScope(app.scope.ID())
			}
			_, err := app.prepare(waitContext(t))
			testcheck.Error(t, err, "invalid authentication or admission executed a unit")
			testcheck.NoError(t, app.host.WaitRetired(waitContext(t), "worker"))
			testcheck.Equal(t, preparations.Load(), 0, "refused peer reached author preparation")
			if name == "scope" && network.count.Load() != 0 {
				t.Fatal("fenced scope opened a connection")
			}
			if name == "client-certificate" {
				session := <-network.sessions
				testcheck.ErrorIs(t, <-session.done, remotesdk.ErrUnauthorized, "server lost original certificate refusal")
			}
		})
	}
}

func TestServerRequiresAPresentStreamAndSigner(t *testing.T) {
	certs := makeCertificates(t)
	server := certs.serverAdapter(t)
	err := server.Serve(t.Context(), (*net.TCPConn)(nil), process.Unit{})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "absent stream")

	certs.server.PrivateKey = (*ed25519.PrivateKey)(nil)
	_, err = remotesdk.NewServer(remotesdk.ServerConfig{
		Identity: certs.server, ClientCAs: certs.roots, ClientCertificate: framevalue.Hash(certs.client.Certificate[0]),
		HandshakeTimeout: time.Second,
	})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "absent signer")
}

func TestUnauthenticatedConnectionCannotWaitWithoutBound(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server, err := remotesdk.NewServer(remotesdk.ServerConfig{Identity: certs.server, ClientCAs: certs.roots, ClientCertificate: framevalue.Hash(certs.client.Certificate[0]), HandshakeTimeout: 100 * time.Millisecond})
	testcheck.NoError(t, err)
	var preparations atomic.Int32
	unit := c.unit(func(context.Context, process.Setup) (process.Prepared, error) {
		preparations.Add(1)
		return process.Prepared{}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	channel, err := net.Dial("tcp", network.address)
	testcheck.NoError(t, err)
	defer channel.Close()
	session := <-network.sessions
	testcheck.ErrorIs(t, <-session.done, context.DeadlineExceeded, "silent connection did not hit its authentication deadline")
	testcheck.Equal(t, preparations.Load(), 0, "unauthenticated connection reached the unit")
}

func TestSilentServerCannotRetainHostPreparation(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	network := listen(t, func(_ context.Context, channel net.Conn) error {
		defer channel.Close()
		_, err := io.Copy(io.Discard, channel)
		return err
	})
	const timeout = 100 * time.Millisecond
	app := newApplication(t, c, network.address, certs.clientTLS(), timeout, echo)
	ctx := waitContext(t)
	if _, err := app.prepare(ctx); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("preparation did not enforce its own deadline: %v", err)
	}
	testcheck.NoError(t, app.host.WaitRetired(ctx, "worker"))
	select {
	case session := <-network.sessions:
		select {
		case err := <-session.done:
			testcheck.NoError(t, err)
		case <-ctx.Done():
			t.Fatal("cancelled TLS dial retained its socket")
		}
	case <-ctx.Done():
		t.Fatal("client did not attempt a connection")
	}
}

func TestDisconnectKeepsOriginalCommandUnknownAcrossNewSession(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server := certs.serverAdapter(t)
	started, finish := make(chan struct{}), make(chan struct{})
	var calls, preparations atomic.Int32
	imports := make(chan frame.Service, 2)
	unit := c.unit(func(_ context.Context, setup process.Setup) (process.Prepared, error) {
		preparations.Add(1)
		imports <- setup.Imports["host"][0].Service
		service, err := c.implement(func(_ context.Context, call frame.Invocation) (framevalue.JSON, error) {
			if call.Kind() == frame.Command {
				if call.CommandID() != "original-command" {
					return framevalue.JSON{}, errors.New("command identity changed")
				}
				if calls.Add(1) == 1 {
					close(started)
					<-finish
				}
			}
			return call.Input(), nil
		})
		return process.Prepared{Exports: map[string]frame.Service{"remote": service}}, err
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, echo)
	finishOnce := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(finishOnce)
	use := app.acquire(t)
	first, oldImport := <-network.sessions, <-imports
	var oldExport frame.Service
	result := make(chan error, 1)
	go func() {
		result <- framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
			oldExport = service
			_, err := c.command.Command(ctx, service, "original-command", "effect")
			return err
		})
	}()
	<-started
	_ = first.channel.Close()
	lost := <-result
	testcheck.ErrorIs(t, lost, frame.ErrOutcomeUnknown, "dispatched command did not remain unknown")
	_, err := use.Close(waitContext(t))
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.host.WaitRetired(waitContext(t), "worker"))
	select {
	case err := <-first.done:
		t.Fatalf("connection close pretended the original remote handler exited: %v", err)
	default:
	}
	if calls.Load() != 1 || preparations.Load() != 1 || network.count.Load() != 1 {
		t.Fatal("disconnect retried an operation or opened a replacement session")
	}
	newUse := app.acquire(t)
	second, newImport := <-network.sessions, <-imports
	if first.channel == second.channel || newImport == oldImport {
		t.Fatal("new session reused the old channel or grant")
	}
	for _, stale := range []frame.Service{oldExport, oldImport} {
		_, err := c.query.Query(waitContext(t), stale, "stale")
		testcheck.Error(t, err, "old reference rebound to a new session")
	}
	testcheck.NoError(t, framehost.BorrowExport(waitContext(t), newUse, app.export, func(ctx context.Context, service frame.Service) error {
		output, err := c.query.Query(ctx, service, "new session")
		if err == nil && output != "new session" {
			return errors.New("new session returned an old result")
		}
		return err
	}))
	finishOnce()
	<-first.done
	if calls.Load() != 1 || !errors.Is(lost, frame.ErrOutcomeUnknown) {
		t.Fatal("late completion or reconnect rewrote the original outcome")
	}
}

func TestDisconnectJoinsOriginalReverseHandlerBeforeLocalRelease(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server := certs.serverAdapter(t)
	started, finish := make(chan struct{}), make(chan struct{})
	unit := c.unit(func(_ context.Context, setup process.Setup) (process.Prepared, error) {
		return process.Prepared{Exports: map[string]frame.Service{"remote": setup.Imports["host"][0].Service}}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, func(_ context.Context, call frame.Invocation) (framevalue.JSON, error) {
		close(started)
		<-finish
		return call.Input(), nil
	})
	finishOnce := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(finishOnce)
	use := app.acquire(t)
	session := <-network.sessions
	result := make(chan error, 1)
	go func() {
		result <- framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
			_, err := c.query.Query(ctx, service, "held handler")
			return err
		})
	}()
	<-started
	_ = session.channel.Close()
	if err := <-result; !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	testcheck.ErrorIs(t, app.host.WaitRetired(cancelled, "worker"), context.Canceled, "old reverse handler was released while still running")
	finishOnce()
	_, err := use.Close(waitContext(t))
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.host.WaitRetired(waitContext(t), "worker"))
}

type pausedHello struct {
	io.ReadWriteCloser
	ready   chan struct{}
	proceed chan struct{}
	once    sync.Once
}

func (p *pausedHello) Write(data []byte) (int, error) {
	p.once.Do(func() { close(p.ready); <-p.proceed })
	return p.ReadWriteCloser.Write(data)
}

func TestAdmissionIsRecheckedAfterAuthenticatedSlowHello(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	ready, proceed := make(chan struct{}), make(chan struct{})
	var preparations atomic.Int32
	unit := c.unit(func(context.Context, process.Setup) (process.Prepared, error) {
		preparations.Add(1)
		service, err := c.implement(echo)
		return process.Prepared{Exports: map[string]frame.Service{"remote": service}}, err
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error {
		secured := tls.Server(channel, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certs.server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: certs.roots})
		defer secured.Close()
		if err := secured.HandshakeContext(ctx); err != nil {
			return err
		}
		return process.Serve(ctx, &pausedHello{ReadWriteCloser: secured, ready: ready, proceed: proceed}, unit)
	})
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, echo)
	proceedOnce := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(proceedOnce)
	result := make(chan error, 1)
	go func() {
		_, err := app.prepare(waitContext(t))
		result <- err
	}()
	<-ready
	app.gate.FenceScope(app.scope.ID())
	proceedOnce()
	testcheck.Error(t, <-result, "revoked original scope survived hello")
	testcheck.NoError(t, app.host.WaitRetired(waitContext(t), "worker"))
	testcheck.Equal(t, preparations.Load(), 0, "slow hello dispatched author preparation after fencing")
}

func TestAuthoredTextInspectorUsesActualRemoteService(t *testing.T) {
	certs := makeCertificates(t)
	contracts, err := remoteauthor.NewContracts()
	testcheck.NoError(t, err)
	server := certs.serverAdapter(t)
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, contracts.Unit()) })
	for _, label := range []string{"first workspace", "second workspace"} {
		client, err := remoteauthor.Open(waitContext(t), network.address, certs.clientTLS(), label)
		testcheck.NoError(t, err)
		report, inspectErr := client.Inspect(waitContext(t), "first\nsecond\n")
		closeErr := client.Close(waitContext(t))
		testcheck.NoError(t, errors.Join(inspectErr, closeErr))
		if report.Label != label || report.Bytes != 13 || report.Lines != 2 || report.Digest != framevalue.Hash([]byte("first\nsecond\n")) {
			t.Fatalf("authored remote service returned %+v", report)
		}
		session := <-network.sessions
		testcheck.NoError(t, <-session.done)
	}
	testcheck.Equal(t, network.count.Load(), 2, "an explicitly reopened client did not create a new session")
}

func TestArchivedTargetsAreIndependentAcrossConfigurationChanges(t *testing.T) {
	ctx := waitContext(t)
	contracts := makeContracts(t)
	const unitID = "worker"
	const output = "remote"
	type fixture struct {
		target  remote.Target
		network *listener
	}
	serve := func(ref frame.UnitRef, label string) fixture {
		t.Helper()
		certs := makeCertificates(t)
		server := certs.serverAdapter(t)
		unit := process.Unit{
			ID: unitID, Exports: map[string]frame.Capability{output: contracts.api},
			Prepare: func(context.Context, process.Setup) (process.Prepared, error) {
				service, err := contracts.implement(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
					return framevalue.EncodeJSON(label)
				})
				return process.Prepared{Exports: map[string]frame.Service{output: service}}, err
			},
		}
		network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
		return fixture{target: remote.Target{Unit: ref, Address: network.address, TLS: certs.clientTLS()}, network: network}
	}
	var archive bytes.Buffer
	release, err := distribution.Build(ctx, t.TempDir(), distribution.Manifest{
		Package: "remote.workers", Version: "1",
		Units: []distribution.Unit{{ID: unitID, Profile: remote.Profile, Exports: []distribution.Export{{ExportDeclaration: frame.ExportDeclaration{Name: output, Contract: contracts.ref.Ref()}}}}},
	}, &archive)
	testcheck.NoError(t, err)
	archivePath := filepath.Join(t.TempDir(), "workers.zip")
	testcheck.NoError(t, os.WriteFile(archivePath, archive.Bytes(), 0o600))
	first := serve(frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: "east", Release: release.Digest}, UnitID: unitID}, "east")
	second := serve(frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: "west", Release: release.Digest}, UnitID: unitID}, "west")
	replacement := serve(second.target.Unit, "west after rotation")
	mismatched := second.target
	mismatched.TLS = first.target.TLS
	driver, err := remote.New(remote.Config{
		Targets: []remote.Target{first.target, mismatched}, MaxFrameBytes: 1 << 20, PrepareTimeout: prepareTimeout,
	})
	testcheck.NoError(t, err)
	gate := framehost.NewAdmission()
	authority, err := distribution.Open(distribution.Config{
		Directory: t.TempDir(), Admission: gate,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil },
	})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx := waitContext(t)
		testcheck.Check(t, authority.Remove(ctx, release.Digest))
		testcheck.Check(t, authority.Close(ctx))
	})
	lease, err := authority.ImportArchive(ctx, archivePath, new(framevalue.Hash(archive.Bytes())), nil)
	testcheck.NoError(t, err)
	defer lease.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: gate, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := host.Close(waitContext(t))
		testcheck.Check(t, err)
	})
	testcheck.NoError(t, host.Register(contracts.ref))
	_, err = lease.Install(ctx, host, distribution.Installation{ID: "absent", Enabled: true})
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "unconfigured exact target was installed")
	local := release.Manifest.Units[0]
	local.Resources = []string{"local-entry"}
	testcheck.ErrorIs(t, driver.ValidateArchiveUnit(first.target.Unit.ReleaseRef, local), frame.ErrInvalid, "remote archive accepted a local entry")
	for _, app := range []fixture{first, second} {
		installed, err := lease.Install(ctx, host, distribution.Installation{ID: app.target.Unit.InstallationID, Enabled: true})
		if err != nil || installed.Unit(unitID) != app.target.Unit {
			t.Fatalf("archive changed its installation identity: %+v, %v", installed, err)
		}
		testcheck.Equal(t, app.network.count.Load(), 0, "archive installation opened a connection")
	}
	scope, err := gate.OpenScope(ctx, "approved-targets")
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		_, err := owner.Close(waitContext(t))
		testcheck.Check(t, err)
	})
	acquire := func(target remote.Target) (framehost.Use, error) {
		plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{target.Unit.Export(output, contracts.ref.Ref())}})
		if err != nil {
			return framehost.Use{}, err
		}
		return host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	}
	query := func(target remote.Target, use framehost.Use, want string) {
		t.Helper()
		err := framehost.BorrowExport(ctx, use, target.Unit.Export(output, contracts.ref.Ref()), func(ctx context.Context, service frame.Service) error {
			got, err := contracts.query.Query(ctx, service, "target")
			if err == nil && got != want {
				t.Errorf("query reached %q instead of %q", got, want)
			}
			return err
		})
		testcheck.NoError(t, err)
	}
	if _, err := acquire(second.target); err == nil || errors.Is(err, remote.ErrEndpointUnavailable) {
		t.Fatalf("first target's credentials admitted the second target: %v", err)
	}
	testcheck.NoError(t, host.WaitRetired(ctx, second.target.Unit.InstallationID))
	testcheck.NoError(t, driver.SetTargets([]remote.Target{first.target, second.target}))
	east, err := acquire(first.target)
	testcheck.NoError(t, err)
	west, err := acquire(second.target)
	testcheck.NoError(t, err)
	testcheck.NoError(t, driver.SetTargets([]remote.Target{first.target, replacement.target}))
	testcheck.ErrorIs(t, driver.SetTargets([]remote.Target{first.target, first.target}), frame.ErrInvalid, "duplicate targets advanced configuration")
	query(first.target, east, "east")
	query(second.target, west, "west")
	_, err = west.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Retire(ctx, second.target.Unit.InstallationID))
	testcheck.NoError(t, host.WaitRetired(ctx, second.target.Unit.InstallationID))
	fresh, err := acquire(second.target)
	testcheck.NoError(t, err)
	query(second.target, fresh, "west after rotation")
	query(first.target, east, "east")
	if first.network.count.Load() != 1 || replacement.network.count.Load() != 1 {
		t.Fatal("rotation reopened the unaffected session")
	}
}

func TestOnlyTCPConnectionFailureIsClassifiedAsEndpointUnavailable(t *testing.T) {
	certs, contracts := makeCertificates(t), makeContracts(t)
	conn, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	address := conn.Addr().String()
	testcheck.NoError(t, conn.Close())
	unavailable := newApplication(t, contracts, address, certs.clientTLS(), prepareTimeout, echo)
	_, err = unavailable.prepare(waitContext(t))
	testcheck.ErrorIs(t, err, remote.ErrEndpointUnavailable, "TCP refusal lost its availability category")
	server := certs.serverAdapter(t)
	service := listen(t, func(ctx context.Context, conn net.Conn) error {
		return server.Serve(ctx, conn, contracts.unit(func(context.Context, process.Setup) (process.Prepared, error) {
			return process.Prepared{}, errors.New("unexpected preparation")
		}))
	})
	wrong := certs.clientTLS()
	wrong.ServerName = "other.test"
	denied := newApplication(t, contracts, service.address, wrong, prepareTimeout, echo)
	_, err = denied.prepare(waitContext(t))
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) || errors.Is(err, remote.ErrEndpointUnavailable) {
		t.Fatalf("identity refusal became a connection availability error: %v", err)
	}
}
