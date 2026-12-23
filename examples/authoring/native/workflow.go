package native

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/Tangerg/frame/examples/document"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

const Installation frame.InstallationID = "authored-document"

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
	var roots []frame.ExportRef
	for _, declared := range plugin.Units() {
		unit := declared.Declaration
		for _, export := range unit.Exports {
			roots = append(roots, frame.ExportRef{InstallationID: installed.ID, Release: installed.Release, UnitID: unit.ID, Export: export.Name, Contract: export.Contract})
		}
	}
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: roots})
	if err != nil {
		return Workbench{}, err
	}
	if _, err := host.Activate(ctx, plan); err != nil {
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
	snapshot, err := w.host.Snapshot(ctx, "", w.contracts.Converters.Ref(), w.contracts.Validators.Ref())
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
	Title       string
	Diagnostics []document.Diagnostic
}

// Copies of a View borrow the same file and providers through their original
// Use. Only metadata may be read after the Use has closed.
type View struct {
	use    framehost.Use
	file   *os.File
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
	var converted document.Converted
	if err := framehost.Borrow(ctx, use, p.converter, func(ctx context.Context, values []document.Converter) error {
		var err error
		converted, err = values[0](ctx, reference)
		return err
	}); err != nil {
		return nil, err
	}
	report := Report{Source: reference, Title: converted.Title}
	if err := framehost.Borrow(ctx, use, p.validators, func(ctx context.Context, values []document.Validator) error {
		for _, validate := range values {
			diagnostics, err := validate(ctx, converted)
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
	var file *os.File
	if _, err := work.Cleanup("authored document view", func() error {
		if file == nil {
			return nil
		}
		return file.Close()
	}); err != nil {
		return nil, err
	}
	file, err = newViewFile(p.output)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(file, converted.HTML); err != nil {
		return nil, err
	}
	if err := frame.ContextError(work.Context()); err != nil {
		return nil, err
	}
	return &View{use: use, file: file, report: report}, nil
}

func (v *View) Report() Report {
	if v == nil {
		return Report{}
	}
	result := v.report
	result.Diagnostics = slices.Clone(result.Diagnostics)
	return result
}

func (v *View) Binding() framehost.BindingSnapshot {
	if v == nil {
		return framehost.BindingSnapshot{}
	}
	return v.use.Binding()
}

func (v *View) WithReader(ctx context.Context, read func(context.Context, io.Reader) error) error {
	if v == nil || read == nil {
		return frame.ErrInvalid
	}
	work, err := v.use.Enter(ctx)
	if err != nil {
		return err
	}
	defer work.Finish()
	return read(work.Context(), &viewReader{file: v.file})
}

// Each borrow has its own offset. SectionReader.Outer would also expose
// the underlying writable file and its Close method.
type viewReader struct {
	file   *os.File
	offset int64
}

func (r *viewReader) Read(p []byte) (int, error) {
	n, err := r.file.ReadAt(p, r.offset)
	r.offset += int64(n)
	return n, err
}

func (v *View) Close(ctx context.Context) error {
	if v == nil {
		return frame.ErrInvalid
	}
	_, err := v.use.Close(ctx)
	return err
}
