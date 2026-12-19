package native

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

const Installation framehost.InstallationID = "authored-document"

type Workbench struct {
	host      framehost.Host
	contracts document.Contracts
	scope     framehost.ScopeGrant
	output    string
}

func (w Workbench) Host() framehost.Host          { return w.host }
func (w Workbench) Contracts() document.Contracts { return w.contracts }

func Open(ctx context.Context, config Configuration, outputDirectory string) (_ Workbench, err error) {
	if outputDirectory == "" {
		return Workbench{}, errors.New("authoring: output directory is required")
	}
	contracts, err := document.NewContracts()
	if err != nil {
		return Workbench{}, err
	}
	host, err := framehost.New(ctx, framehost.Config{})
	if err != nil {
		return Workbench{}, err
	}
	defer func() {
		if err != nil {
			_, closeErr := host.Close(context.WithoutCancel(ctx))
			err = errors.Join(err, closeErr)
		}
	}()
	if err := host.Register(contracts.Files, contracts.Converters, contracts.Validators); err != nil {
		return Workbench{}, err
	}
	plugin, err := Plugin(contracts)
	if err != nil {
		return Workbench{}, err
	}
	configuration, err := json.Marshal(config)
	if err != nil {
		return Workbench{}, err
	}
	installed, err := host.Install(ctx, framehost.InstallationConfig{ID: Installation, Plugin: plugin, Configuration: configuration, Enabled: true})
	if err != nil {
		return Workbench{}, err
	}
	var roots []framehost.ExportRef
	for _, unit := range plugin.Units() {
		for _, export := range unit.Exports {
			roots = append(roots, framehost.ExportRef{InstallationID: installed.ID, Release: installed.Release, UnitID: unit.ID, Export: export.Name, Contract: export.Contract})
		}
	}
	if _, err := host.Activate(ctx, roots...); err != nil {
		return Workbench{}, err
	}
	scope, err := host.Admission().OpenScope(ctx, "authoring:documents")
	if err != nil {
		return Workbench{}, err
	}
	return Workbench{host: host, contracts: contracts, scope: scope, output: outputDirectory}, nil
}

func (w Workbench) Close(ctx context.Context) error {
	_, err := w.host.Close(ctx)
	return err
}

type Prepared struct {
	host       framehost.Host
	scope      framehost.ScopeGrant
	plan       framehost.BindingPlan
	converter  framehost.Selection[document.ConverterMetadata, document.Converter]
	validators framehost.Selection[document.ValidatorMetadata, document.Validator]
	output     string
}

// Prepare applies consumer policy to one snapshot of both Points. Acquisition
// later validates that same complete read set; it does not select again.
func (w Workbench) Prepare(ctx context.Context) (*Prepared, error) {
	snapshot, err := w.host.Snapshot(ctx, w.contracts.Converters.Ref(), w.contracts.Validators.Ref())
	if err != nil {
		return nil, err
	}
	converter, err := framehost.SelectOne(snapshot, w.contracts.Converters, textConverterRule, document.PreferredConverter(textFormat))
	if err != nil {
		return nil, err
	}
	validators, err := framehost.SelectMany(snapshot, w.contracts.Validators, document.ValidationOrderRule, document.OrderValidators)
	if err != nil {
		return nil, err
	}
	plan, err := framehost.Capture(snapshot, converter.Ref(), validators.Ref())
	if err != nil {
		return nil, err
	}
	return &Prepared{host: w.host, scope: w.scope, plan: plan, converter: converter, validators: validators, output: w.output}, nil
}

type Report struct {
	Source      document.DocumentRef
	Converted   document.Converted
	Diagnostics []document.Diagnostic
}

// View is an acquired resource result. Its real temporary file and all selected
// providers remain in the original Use until Close or caller-lifetime closure.
type View struct {
	resource *viewResource
}

// Copies of a View share one resource and its cleanup.
type viewResource struct {
	use    framehost.Use
	file   *os.File
	size   int64
	report Report
}

func (p *Prepared) Acquire(ctx context.Context, owner frame.Lifetime, reference document.DocumentRef) (view *View, err error) {
	use, err := p.host.Acquire(ctx, p.plan, framehost.UseConfig{Owner: owner, Scope: p.scope})
	if err != nil {
		return nil, err
	}
	defer func() {
		if view == nil {
			_, closeErr := use.Close(context.WithoutCancel(ctx))
			err = errors.Join(err, closeErr)
		}
	}()
	report := Report{Source: reference}
	if err := framehost.Borrow(ctx, use, p.converter, func(ctx context.Context, values []document.Converter) error {
		var err error
		report.Converted, err = values[0](ctx, reference)
		return err
	}); err != nil {
		return nil, err
	}
	if err := framehost.Borrow(ctx, use, p.validators, func(ctx context.Context, values []document.Validator) error {
		for _, validate := range values {
			diagnostics, err := validate(ctx, report.Converted)
			if err != nil {
				return err
			}
			report.Diagnostics = append(report.Diagnostics, diagnostics...)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	work, err := use.Enter(ctx)
	if err != nil {
		return nil, err
	}
	defer work.Finish()
	result := &viewResource{use: use, report: report}
	if _, err := work.Cleanup("authored document view", result.releaseFile); err != nil {
		return nil, err
	}
	result.file, err = os.CreateTemp(p.output, "view-*.html")
	if err != nil {
		return nil, err
	}
	written, err := io.WriteString(result.file, report.Converted.HTML)
	if err != nil {
		return nil, err
	}
	if err := frame.ContextError(work.Context()); err != nil {
		return nil, err
	}
	result.size = int64(written)
	return &View{resource: result}, nil
}

func (v *viewResource) releaseFile() error {
	if v.file == nil {
		return nil
	}
	closeErr := v.file.Close()
	removeErr := os.Remove(v.file.Name())
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(closeErr, removeErr)
}

func (v *View) Report() Report {
	if v == nil || v.resource == nil {
		return Report{}
	}
	result := v.resource.report
	result.Diagnostics = slices.Clone(result.Diagnostics)
	return result
}

func (v *View) Binding() framehost.BindingSnapshot {
	if v == nil || v.resource == nil {
		return framehost.BindingSnapshot{}
	}
	return v.resource.use.Binding()
}

func (v *View) WithReader(ctx context.Context, read func(context.Context, io.Reader) error) error {
	if v == nil || v.resource == nil {
		return frame.ErrInvalid
	}
	resource := v.resource
	work, err := resource.use.Enter(ctx)
	if err != nil {
		return err
	}
	defer work.Finish()
	return read(work.Context(), io.NewSectionReader(resource.file, 0, resource.size))
}

func (v *View) Close(ctx context.Context) error {
	if v == nil || v.resource == nil {
		return frame.ErrInvalid
	}
	_, err := v.resource.use.Close(ctx)
	return err
}
