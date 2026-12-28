package author

import (
	jsonv1 "encoding/json"

	"github.com/Tangerg/frame/internal/localfile"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const RegistrationsFile = "development-contracts.json"

type contractRegistration struct {
	Ref        frame.ContractRef `json:"ref"`
	Descriptor string            `json:"descriptor"`
}

func WriteRegistrations(path string, declarations ...frame.Declaration) error {
	registrations := lo.Map(declarations, func(declaration frame.Declaration, _ int) contractRegistration {
		return contractRegistration{Ref: declaration.Ref(), Descriptor: string(declaration.Descriptor())}
	})
	data, err := jsonv1.MarshalIndent(registrations, "", "  ")
	if err != nil {
		return err
	}
	return localfile.WriteGenerated(path, append(data, '\n'))
}

func RegisterContracts(path string, h framehost.Host) ([]frame.ContractRef, error) {
	data, err := localfile.ReadRegular(path, maxDeclarationBytes)
	if err != nil {
		return nil, err
	}
	var registrations []contractRegistration
	if err := framevalue.DecodeValue(data, &registrations, path); err != nil {
		return nil, err
	}
	declarations := make([]frame.Declaration, 0, len(registrations))
	var points []frame.ContractRef
	for _, registration := range registrations {
		declaration, err := frame.ParseDeclaration(registration.Ref, []byte(registration.Descriptor))
		if err != nil {
			return nil, err
		}
		declarations = append(declarations, declaration)
		if registration.Ref.Kind == frame.PointKind {
			points = append(points, registration.Ref)
		}
	}
	if err := h.Register(declarations...); err != nil {
		return nil, err
	}
	return points, nil
}
