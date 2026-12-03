package remote_test

import (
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	remoteauthor "github.com/Tangerg/frame/examples/authoring/remote"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/remote"
	"github.com/Tangerg/frame/value"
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
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "remote acceptance CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, public, key)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(issuer)
	leaf := func(serial int64, usage x509.ExtKeyUsage) tls.Certificate {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{"worker.test"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		encoded, err := x509.CreateCertificate(rand.Reader, cert, issuer, public, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: private}
	}
	return certificates{roots: roots, server: leaf(2, x509.ExtKeyUsageServerAuth), client: leaf(3, x509.ExtKeyUsageClientAuth), different: leaf(4, x509.ExtKeyUsageClientAuth)}
}

func (c certificates) clientTLS() remote.ClientTLS {
	return remote.ClientTLS{ServerName: "worker.test", RootCAs: c.roots, Identity: c.client}
}

func (c certificates) serverAdapter(t testing.TB) *remote.Server {
	t.Helper()
	server, err := remote.NewServer(remote.ServerConfig{Identity: c.server, ClientCAs: c.roots, ClientCertificate: value.Hash(c.client.Certificate[0]), HandshakeTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

type contracts struct {
	query   frame.TypedMethod[string, string]
	command frame.TypedMethod[string, string]
	api     *frame.Capability
	ref     framehost.Contract[frame.Service]
}

func makeContracts(t testing.TB) contracts {
	t.Helper()
	query, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	if err != nil {
		t.Fatal(err)
	}
	command, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "write", Kind: frame.Command})
	if err != nil {
		t.Fatal(err)
	}
	api, err := frame.NewCapability("test.remote", query.Descriptor(), command.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := framehost.NewPortableContract[frame.Service]("1", api)
	if err != nil {
		t.Fatal(err)
	}
	return contracts{query, command, api, ref}
}

func (c contracts) unit(prepare func(context.Context, process.Setup) (process.Prepared, error)) process.Unit {
	return process.Unit{ID: "worker", Imports: map[string]*frame.Capability{"host": c.api}, Exports: map[string]*frame.Capability{"remote": c.api}, Prepare: prepare}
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
	if err != nil {
		t.Fatal(err)
	}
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
	target framehost.UnitRef
	export framehost.ExportRef
}

const prepareTimeout = 5 * time.Second

func newApplication(t testing.TB, c contracts, address string, client remote.ClientTLS, timeout time.Duration, service frame.Service) application {
	t.Helper()
	gate := framehost.NewAdmission()
	// Cleanup owns the Host lifetime. Each operation gets its own wait deadline.
	h, err := framehost.New(context.Background(), framehost.Config{Authority: gate})
	if err != nil {
		t.Fatal(err)
	}
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if _, err := owner.Close(waitContext(t)); err != nil {
			t.Error(err)
		}
		if _, err := h.Close(waitContext(t)); err != nil {
			t.Error(err)
		}
	})
	if err := h.Register(c.ref); err != nil {
		t.Fatal(err)
	}
	hostPlugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("test host")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "native", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "host", Contract: c.ref.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Export("host", c.ref).Value(service)}, nil
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Install(waitContext(t), framehost.InstallationConfig{ID: "host", Plugin: hostPlugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	provider := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: "host", Release: hostPlugin.Revision()}, UnitID: "native"}.Export("host", c.ref.Ref())
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("test remote")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: "worker", Profile: remote.Profile, Imports: []framehost.ImportDeclaration{{Slot: "host", Contract: c.ref.Ref()}}, Exports: []framehost.ExportDeclaration{{Name: "remote", Contract: c.ref.Ref()}}, Fixed: []framehost.SlotProviders{{Slot: "host", Providers: []framehost.ExportRef{provider}}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	target := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: "worker", Release: plugin.Revision()}, UnitID: "worker"}
	driver, err := remote.New(remote.Config{Targets: []remote.Target{{Unit: target, Address: address, TLS: client}}, MaxFrameBytes: 1 << 20, PrepareTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Install(waitContext(t), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	scope, err := gate.OpenScope(waitContext(t), "approved-client")
	if err != nil {
		t.Fatal(err)
	}
	return application{h, gate, scope, owner, target, target.Export("remote", c.ref.Ref())}
}

func (a application) acquire(t testing.TB) framehost.Use {
	t.Helper()
	use, err := a.prepare(waitContext(t))
	if err != nil {
		t.Fatal(err)
	}
	return use
}

func (a application) prepare(ctx context.Context) (framehost.Use, error) {
	plan, err := a.host.Plan(ctx, a.export)
	if err != nil {
		return framehost.Use{}, err
	}
	return a.host.Acquire(ctx, plan, framehost.UseConfig{Owner: a.owner, Scope: a.scope})
}

func echo(_ context.Context, call frame.Invocation) (value.JSON, error) { return call.Input(), nil }

func TestAuthenticatedConnectionCarriesBoundedCallsBothWays(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server := certs.serverAdapter(t)
	var prepared, reverse atomic.Int32
	unit := c.unit(func(_ context.Context, setup process.Setup) (process.Prepared, error) {
		prepared.Add(1)
		if len(setup.Imports["host"]) != 1 || setup.Imports["host"][0].Source.InstallationID != "host" {
			return process.Prepared{}, frame.ErrContractMismatch
		}
		return process.Prepared{Exports: map[string]frame.Service{"remote": frame.Handler(func(ctx context.Context, call frame.Invocation) (value.JSON, error) {
			return setup.Imports["host"][0].Service.Invoke(ctx, call)
		})}}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, frame.Handler(func(ctx context.Context, call frame.Invocation) (value.JSON, error) {
		reverse.Add(1)
		return echo(ctx, call)
	}))
	use := app.acquire(t)
	for _, input := range []string{strings.Repeat("x", 768<<10), "small after large"} {
		if err := framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
			output, err := c.query.Query(ctx, service, input)
			if err == nil && output != input {
				return errors.New("duplex result changed")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := framehost.BorrowExport(waitContext(t), use, app.export, func(ctx context.Context, service frame.Service) error {
		_, err := c.query.Query(ctx, service, strings.Repeat("x", 1<<20))
		var problem *process.Problem
		if !errors.As(err, &problem) || problem.Code != "capacity" || errors.Is(err, frame.ErrOutcomeUnknown) {
			return errors.New("oversized request was not refused before dispatch")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if prepared.Load() != 1 || reverse.Load() != 2 || network.count.Load() != 1 {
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
				return process.Prepared{Exports: map[string]frame.Service{"remote": frame.Handler(echo)}}, nil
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
			app := newApplication(t, c, network.address, client, prepareTimeout, frame.Handler(echo))
			if name == "scope" {
				app.gate.FenceScope(app.scope.ID())
			}
			if _, err := app.prepare(waitContext(t)); err == nil {
				t.Fatal("invalid authentication or admission executed a unit")
			}
			if err := app.host.WaitRetired(waitContext(t), "worker"); err != nil {
				t.Fatal(err)
			}
			if preparations.Load() != 0 {
				t.Fatal("refused peer reached author preparation")
			}
			if name == "scope" && network.count.Load() != 0 {
				t.Fatal("fenced scope opened a connection")
			}
			if name == "client-certificate" {
				session := <-network.sessions
				if err := <-session.done; !errors.Is(err, remote.ErrUnauthorized) {
					t.Fatalf("server lost original certificate refusal: %v", err)
				}
			}
		})
	}
}

func TestUnauthenticatedConnectionCannotWaitWithoutBound(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	server, err := remote.NewServer(remote.ServerConfig{Identity: certs.server, ClientCAs: certs.roots, ClientCertificate: value.Hash(certs.client.Certificate[0]), HandshakeTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var preparations atomic.Int32
	unit := c.unit(func(context.Context, process.Setup) (process.Prepared, error) {
		preparations.Add(1)
		return process.Prepared{}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	channel, err := net.Dial("tcp", network.address)
	if err != nil {
		t.Fatal(err)
	}
	defer channel.Close()
	session := <-network.sessions
	if err := <-session.done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("silent connection did not hit its authentication deadline: %v", err)
	}
	if preparations.Load() != 0 {
		t.Fatal("unauthenticated connection reached the unit")
	}
}

func TestSilentServerCannotRetainHostPreparation(t *testing.T) {
	certs, c := makeCertificates(t), makeContracts(t)
	network := listen(t, func(_ context.Context, channel net.Conn) error {
		defer channel.Close()
		_, err := io.Copy(io.Discard, channel)
		return err
	})
	const timeout = 100 * time.Millisecond
	app := newApplication(t, c, network.address, certs.clientTLS(), timeout, frame.Handler(echo))
	ctx := waitContext(t)
	if _, err := app.prepare(ctx); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("preparation did not enforce its own deadline: %v", err)
	}
	if err := app.host.WaitRetired(ctx, "worker"); err != nil {
		t.Fatal(err)
	}
	select {
	case session := <-network.sessions:
		select {
		case err := <-session.done:
			if err != nil {
				t.Fatal(err)
			}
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
		return process.Prepared{Exports: map[string]frame.Service{"remote": frame.Handler(func(_ context.Context, call frame.Invocation) (value.JSON, error) {
			if call.Kind() == frame.Command {
				if call.CommandID() != "original-command" {
					return value.JSON{}, errors.New("command identity changed")
				}
				if calls.Add(1) == 1 {
					close(started)
					<-finish
				}
			}
			return call.Input(), nil
		})}}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, frame.Handler(echo))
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
	if !errors.Is(lost, frame.ErrOutcomeUnknown) {
		t.Fatalf("dispatched command did not remain unknown: %v", lost)
	}
	if _, err := use.Close(waitContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := app.host.WaitRetired(waitContext(t), "worker"); err != nil {
		t.Fatal(err)
	}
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
		if _, err := c.query.Query(waitContext(t), stale, "stale"); err == nil {
			t.Fatal("old reference rebound to a new session")
		}
	}
	if err := framehost.BorrowExport(waitContext(t), newUse, app.export, func(ctx context.Context, service frame.Service) error {
		output, err := c.query.Query(ctx, service, "new session")
		if err == nil && output != "new session" {
			return errors.New("new session returned an old result")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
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
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, frame.Handler(func(_ context.Context, call frame.Invocation) (value.JSON, error) {
		close(started)
		<-finish
		return call.Input(), nil
	}))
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
	if err := app.host.WaitRetired(cancelled, "worker"); !errors.Is(err, context.Canceled) {
		t.Fatalf("old reverse handler was released while still running: %v", err)
	}
	finishOnce()
	if _, err := use.Close(waitContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := app.host.WaitRetired(waitContext(t), "worker"); err != nil {
		t.Fatal(err)
	}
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
		return process.Prepared{Exports: map[string]frame.Service{"remote": frame.Handler(echo)}}, nil
	})
	network := listen(t, func(ctx context.Context, channel net.Conn) error {
		secured := tls.Server(channel, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certs.server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: certs.roots})
		defer secured.Close()
		if err := secured.HandshakeContext(ctx); err != nil {
			return err
		}
		return process.Serve(ctx, &pausedHello{ReadWriteCloser: secured, ready: ready, proceed: proceed}, unit)
	})
	app := newApplication(t, c, network.address, certs.clientTLS(), prepareTimeout, frame.Handler(echo))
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
	if err := <-result; err == nil {
		t.Fatal("revoked original scope survived hello")
	}
	if err := app.host.WaitRetired(waitContext(t), "worker"); err != nil {
		t.Fatal(err)
	}
	if preparations.Load() != 0 {
		t.Fatal("slow hello dispatched author preparation after fencing")
	}
}

func TestAuthoredTextInspectorUsesActualRemoteService(t *testing.T) {
	certs := makeCertificates(t)
	contracts, err := remoteauthor.NewContracts()
	if err != nil {
		t.Fatal(err)
	}
	server := certs.serverAdapter(t)
	network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, contracts.Unit()) })
	for _, label := range []string{"first workspace", "second workspace"} {
		client, err := remoteauthor.Open(waitContext(t), network.address, certs.clientTLS(), label)
		if err != nil {
			t.Fatal(err)
		}
		report, inspectErr := client.Inspect(waitContext(t), "first\nsecond\n")
		closeErr := client.Close(waitContext(t))
		if err := errors.Join(inspectErr, closeErr); err != nil {
			t.Fatal(err)
		}
		if report.Label != label || report.Bytes != 13 || report.Lines != 2 || report.Digest != value.Hash([]byte("first\nsecond\n")) {
			t.Fatalf("authored remote service returned %+v", report)
		}
		session := <-network.sessions
		if err := <-session.done; err != nil {
			t.Fatal(err)
		}
	}
	if network.count.Load() != 2 {
		t.Fatal("an explicitly reopened client did not create a new session")
	}
}
