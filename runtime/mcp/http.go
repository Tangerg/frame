package mcp

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
	sdk "github.com/Tangerg/go-sdk/mcp"
	"github.com/samber/lo"
)

const (
	noSSEReconnects      = -1
	eventStreamMediaType = "text/event-stream"
)

// HTTPTarget is the MCP server of one approved release. Client supplies its TLS
// trust and authentication.
type HTTPTarget struct {
	Unit     frame.UnitRef
	Endpoint string
	Client   *http.Client
}

type HTTPConfig struct {
	Protocol       Protocol
	Targets        []HTTPTarget
	MaxFrameBytes  int
	PrepareTimeout time.Duration
}

type HTTPDriver struct {
	protocol Protocol
	targets  map[frame.UnitRef]httpTarget
	maximum  int
	timeout  time.Duration
}

type httpTarget struct {
	url    string
	client *http.Client
}

func NewHTTP(config HTTPConfig) (*HTTPDriver, error) {
	if err := wire.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.PrepareTimeout <= 0 || config.Protocol.bind == nil {
		return nil, fmt.Errorf("%w: HTTPConfig needs a Protocol and a positive PrepareTimeout", frame.ErrInvalid)
	}
	d := &HTTPDriver{protocol: config.Protocol, targets: make(map[frame.UnitRef]httpTarget, len(config.Targets)), maximum: config.MaxFrameBytes, timeout: config.PrepareTimeout}
	for _, target := range config.Targets {
		if err := target.Unit.Validate(); err != nil {
			return nil, err
		}
		if _, exists := d.targets[target.Unit]; exists {
			return nil, fmt.Errorf("%w: HTTPConfig has two targets for unit %s", frame.ErrInvalid, target.Unit)
		}
		endpoint, err := url.Parse(target.Endpoint)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" || target.Client == nil {
			return nil, fmt.Errorf("%w: the target of unit %s needs a Client, and an https Endpoint without credentials and fragment", frame.ErrInvalid, target.Unit)
		}
		client := *target.Client
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		if lo.IsNil(transport) {
			return nil, fmt.Errorf("%w: the Client of unit %s has a nil Transport", frame.ErrInvalid, target.Unit)
		}
		client.Transport = boundedHTTP{transport: transport, maximum: int64(d.maximum)}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		d.targets[target.Unit] = httpTarget{url: endpoint.String(), client: &client}
	}
	return d, nil
}

func (d *HTTPDriver) Profile() frame.Profile { return d.protocol.HTTPProfile() }

var _ distribution.ArchiveDriver = (*HTTPDriver)(nil)

func (d *HTTPDriver) ValidateArchiveUnit(release frame.ReleaseRef, unit distribution.Unit) error {
	if unit.Module != nil || len(unit.Variants) != 0 || len(unit.Resources) != 0 || len(unit.Imports) != 0 {
		return fmt.Errorf("%w: a unit whose MCP server is reached over HTTPS has only exports", frame.ErrInvalid)
	}
	if err := unit.Declaration().RequirePortable(); err != nil {
		return err
	}
	_, err := d.target(frame.UnitRef{ReleaseRef: release, UnitID: unit.ID})
	return err
}

func (d *HTTPDriver) target(unit frame.UnitRef) (httpTarget, error) {
	target, found := d.targets[unit]
	if !found {
		return httpTarget{}, fmt.Errorf("%w: HTTPConfig has no target for unit %s of release %s", framehost.ErrUnavailable, unit, unit.Release)
	}
	return target, nil
}

func (d *HTTPDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	target, err := d.target(setup.Binding().Source)
	if err != nil {
		return nil, err
	}
	bound, err := d.protocol.bind(setup, nil, d.maximum)
	if err != nil {
		return nil, err
	}
	if _, err := setup.Own(frame.Resource{Name: "the connection to the MCP server", Close: func(ctx context.Context) (frame.ReleaseState, error) {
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
		return nil, errors.Join(tooLargeToSend(int(t.maximum)), request.Body.Close())
	}
	response, err := t.transport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType != eventStreamMediaType || response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		response.Body = http.MaxBytesReader(nil, response.Body, t.maximum)
	}
	return response, nil
}
