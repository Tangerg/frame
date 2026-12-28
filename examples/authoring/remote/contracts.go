package remoteauthor

import (
	"context"
	"fmt"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type Report struct {
	Label  string            `json:"label"`
	Bytes  int               `json:"bytes"`
	Lines  int               `json:"lines"`
	Digest framevalue.Digest `json:"digest"`
}

const (
	inspectorUnit    frame.UnitID = "inspector"
	attributionUnit  frame.UnitID = "attribution"
	attributionSlot               = "attribution"
	labelExport                   = "label"
	inspectionExport              = "inspect"
)

type Contracts struct {
	inspect   frame.TypedMethod[string, Report]
	readLabel frame.TypedMethod[struct{}, string]
	reports   frame.Contract[frame.Service]
	labels    frame.Contract[frame.Service]
	report    frame.Capability
	label     frame.Capability
}

func NewContracts() (*Contracts, error) {
	inspect, err := frame.NewTypedMethod[string, Report](frame.MethodConfig{Name: inspectionExport, Kind: frame.Query})
	if err != nil {
		return nil, err
	}
	label, err := frame.NewTypedMethod[struct{}, string](frame.MethodConfig{Name: labelExport, Kind: frame.Query})
	if err != nil {
		return nil, err
	}
	reports, err := frame.NewCapability("author.remote.text-inspection", inspect.Method())
	if err != nil {
		return nil, err
	}
	labels, err := frame.NewCapability("author.remote.attribution", label.Method())
	if err != nil {
		return nil, err
	}
	reportRef, err := frame.NewPortableContract[frame.Service]("1", reports)
	if err != nil {
		return nil, err
	}
	labelRef, err := frame.NewPortableContract[frame.Service]("1", labels)
	if err != nil {
		return nil, err
	}
	return &Contracts{inspect: inspect, readLabel: label, reports: reportRef, labels: labelRef, report: reports, label: labels}, nil
}

func (c *Contracts) Unit() process.Unit {
	return process.Unit{
		ID: inspectorUnit, Imports: map[string]frame.Capability{attributionSlot: c.label}, Exports: map[string]frame.Capability{inspectionExport: c.report},
		Prepare: func(_ context.Context, setup process.Setup) (process.Prepared, error) {
			imports := setup.Imports[attributionSlot]
			if len(imports) != 1 {
				return process.Prepared{}, fmt.Errorf("%w: the import %s has %d providers and needs one", frame.ErrContractMismatch, attributionSlot, len(imports))
			}
			member, err := c.inspect.ImplementQuery(func(ctx context.Context, input string) (Report, error) {
				label, err := c.readLabel.Query(ctx, imports[0].Service, struct{}{})
				if err != nil {
					return Report{}, err
				}
				lines := strings.Count(input, "\n")
				if input != "" && !strings.HasSuffix(input, "\n") {
					lines++
				}
				return Report{Label: label, Bytes: len(input), Lines: lines, Digest: framevalue.Hash([]byte(input))}, nil
			})
			if err != nil {
				return process.Prepared{}, err
			}
			service, err := frame.Implement(c.report, member)
			if err != nil {
				return process.Prepared{}, err
			}
			return process.Prepared{Exports: map[string]frame.Service{inspectionExport: service}}, nil
		},
	}
}

func (c *Contracts) attribution(label string) (frame.Service, error) {
	member, err := c.readLabel.ImplementQuery(func(context.Context, struct{}) (string, error) { return label, nil })
	if err != nil {
		return frame.Service{}, err
	}
	return frame.Implement(c.label, member)
}
