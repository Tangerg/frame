package mcp

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const (
	HTTPToolsProfile         framehost.Profile = "mcp-http-tools"
	HTTPPromptsProfile       framehost.Profile = "mcp-http-prompts"
	HTTPTextResourcesProfile framehost.Profile = "mcp-http-text-resources"
	noSSEReconnects                            = -1
	eventStreamMediaType                       = "text/event-stream"
)

// HTTPTarget is application configuration for one approved unit release. The
// client supplies the host's TLS trust and authentication outside the archive.
type HTTPTarget struct {
	Unit     framehost.UnitRef
	Endpoint string
	Client   *http.Client
}

type HTTPConfig struct {
	Protocol       HTTPProtocol
	Targets        []HTTPTarget
	MaxFrameBytes  int
	PrepareTimeout time.Duration
}

type HTTPDriver struct {
	protocol HTTPProtocol
	targets  map[framehost.UnitRef]httpTarget
	maximum  int
	timeout  time.Duration
}

// HTTPProtocol freezes the approved operations before the transport is opened.
type HTTPProtocol interface {
	httpProfile() framehost.Profile
	bind(framehost.Setup, process.ExportMetadata, int) (boundSession, error)
}

type boundSession interface {
	process.Connection
	open(context.Context, sdk.Transport) ([]framehost.ExportValue, error)
}

type httpTarget struct {
	url    string
	client *http.Client
}

func NewHTTP(config HTTPConfig) (*HTTPDriver, error) {
	if err := process.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.PrepareTimeout <= 0 || value.IsNil(config.Protocol) {
		return nil, fmt.Errorf("%w: mcp http requires a protocol and preparation timeout", frame.ErrInvalid)
	}
	d := &HTTPDriver{protocol: config.Protocol, targets: make(map[framehost.UnitRef]httpTarget, len(config.Targets)), maximum: config.MaxFrameBytes, timeout: config.PrepareTimeout}
	for _, target := range config.Targets {
		if err := target.Unit.Validate(); err != nil {
			return nil, err
		}
		if _, exists := d.targets[target.Unit]; exists {
			return nil, fmt.Errorf("%w: duplicate mcp http target for %q", frame.ErrInvalid, target.Unit.UnitID)
		}
		endpoint, err := url.Parse(target.Endpoint)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" || target.Client == nil {
			return nil, fmt.Errorf("%w: mcp target requires an https endpoint and an application client", frame.ErrInvalid)
		}
		client := *target.Client
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		client.Transport = boundedHTTP{transport: transport, maximum: int64(d.maximum)}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		d.targets[target.Unit] = httpTarget{url: endpoint.String(), client: &client}
	}
	return d, nil
}

func (d *HTTPDriver) Profile() framehost.Profile { return d.protocol.httpProfile() }

func (d *HTTPDriver) ValidateArchiveUnit(ref framehost.UnitRef, unit distribution.Unit) error {
	if unit.Profile != d.Profile() || unit.ID != ref.UnitID || unit.Module != nil || len(unit.Variants) != 0 || len(unit.Resources) != 0 || len(unit.Imports) != 0 {
		return fmt.Errorf("%w: mcp http requires a declaration-only export unit", distribution.ErrInvalid)
	}
	if err := unit.Declaration().RequirePortable(); err != nil {
		return err
	}
	if _, found := d.targets[ref]; !found {
		return framehost.ErrUnavailable
	}
	return nil
}

func (d *HTTPDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if value.IsNil(ctx) || !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if setup.Unit().Profile != d.Profile() {
		return nil, frame.ErrContractMismatch
	}
	target, found := d.targets[setup.Binding().Source]
	if !found {
		return nil, fmt.Errorf("%w: missing approved mcp https target", framehost.ErrUnavailable)
	}
	bound, err := d.protocol.bind(setup, nil, d.maximum)
	if err != nil {
		return nil, err
	}
	if _, err := setup.Own(frame.Resource{Name: "mcp https session", Close: func(ctx context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, bound.Close(ctx)
	}}); err != nil {
		return nil, err
	}
	if err := setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	return bound.open(ctx, &sdk.StreamableClientTransport{
		Endpoint: target.url, HTTPClient: target.client, MaxEventSize: d.maximum,
		DisableStandaloneSSE: true, MaxRetries: noSSEReconnects,
	})
}

type boundedHTTP struct {
	transport http.RoundTripper
	maximum   int64
}

func (t boundedHTTP) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.ContentLength > t.maximum {
		return nil, fmt.Errorf("%w: mcp http request exceeds its frame limit", frame.ErrCapacity)
	}
	observation, err := observeHTTPRequest(request)
	if err != nil {
		return nil, err
	}
	response, err := t.transport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType != eventStreamMediaType || response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		response.Body = http.MaxBytesReader(nil, response.Body, t.maximum)
	}
	if observation != nil {
		observation.attach(response, contentType, t.maximum)
	}
	return response, nil
}
