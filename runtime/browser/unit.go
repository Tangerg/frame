package browser

import (
	"context"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// emptyConfiguration is the public configuration of a unit whose installation
// projects nothing to the browser.
const emptyConfiguration = `{}`

func (b *Bridge) plannedUnit(ctx context.Context, setup framehost.Setup) (PlannedUnit, error) {
	binding := setup.Binding()
	module, err := b.config.Source.Module(ctx, binding)
	if err != nil {
		return PlannedUnit{}, err
	}
	if module.Path == "" || module.Digest.Validate() != nil {
		return PlannedUnit{}, frame.ErrInvalid
	}
	configuration, err := b.publicConfiguration(ctx, setup)
	if err != nil {
		return PlannedUnit{}, err
	}
	unit := PlannedUnit{
		Source:            binding.Source,
		ConfigurationJSON: configuration,
		Module:            module,
		Imports:           []Import{},
		Exports:           setup.Unit().Exports,
	}
	for _, bound := range binding.Imports {
		imported, err := b.plannedImport(ctx, setup, bound.ImportRequirement)
		if err != nil {
			return PlannedUnit{}, err
		}
		unit.Imports = append(unit.Imports, imported)
	}
	return unit, nil
}

func (b *Bridge) publicConfiguration(ctx context.Context, setup framehost.Setup) (string, error) {
	if b.config.PublicConfiguration == nil {
		return emptyConfiguration, nil
	}
	configuration, err := b.config.PublicConfiguration(ctx, setup)
	if err != nil {
		return "", err
	}
	if len(configuration) == 0 {
		return emptyConfiguration, nil
	}
	if _, err := framevalue.ParseJSON(configuration); err != nil {
		return "", err
	}
	return string(configuration), nil
}

// plannedImport projects one approved import: an object of this Realm, a
// Portable transport bound by RemoteSource, or an accepted absence. The Host
// has already matched each provider's contract to the requirement.
func (b *Bridge) plannedImport(ctx context.Context, setup framehost.Setup, declaration frame.ImportRequirement) (Import, error) {
	values, err := setup.Imports(declaration.Slot)
	if err != nil {
		return Import{}, err
	}
	switch len(values) {
	case 0:
		return Import{Slot: declaration.Slot, Absent: &declaration.Contract}, nil
	case 1:
	default:
		return Import{}, fmt.Errorf("%w: browser import slot requires one exact value", frame.ErrContractMismatch)
	}
	if object, ok := values[0].Value.(Object); ok {
		return Import{Slot: declaration.Slot, Local: object.ID}, nil
	}
	if declaration.Contract.Mode != frame.PortableMode || b.config.Remote == nil {
		return Import{}, frame.ErrContractMismatch
	}
	token, err := b.config.Remote.Import(ctx, setup, values[0])
	if err != nil {
		return Import{}, err
	}
	return Import{Slot: declaration.Slot, Remote: &RemoteImport{Source: values[0].Source, Token: token}}, nil
}
