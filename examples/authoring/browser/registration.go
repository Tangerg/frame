package browserauthor

import (
	"encoding/json"

	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

const RegistrationsFile = "development-contracts.json"

type contractRegistration struct {
	Ref        host.ContractRef `json:"ref"`
	Descriptor string           `json:"descriptor"`
}

func WriteRegistrations(path string, declarations ...host.Declaration) error {
	registrations := make([]contractRegistration, 0, len(declarations))
	for _, declaration := range declarations {
		registrations = append(registrations, contractRegistration{
			Ref: declaration.Ref(), Descriptor: string(declaration.Descriptor()),
		})
	}
	data, err := json.MarshalIndent(registrations, "", "  ")
	if err != nil {
		return err
	}
	return localfile.WriteGenerated(path, append(data, '\n'))
}

func RegisterContracts(path string, h host.Host) ([]host.ContractRef, error) {
	data, err := localfile.ReadRegular(path, maxDeclarationBytes)
	if err != nil {
		return nil, err
	}
	var registrations []contractRegistration
	if err := value.DecodeValue(data, &registrations, "author contract registrations"); err != nil {
		return nil, err
	}
	var points []host.ContractRef
	for _, registration := range registrations {
		if err := h.RegisterDescriptor(registration.Ref, []byte(registration.Descriptor)); err != nil {
			return nil, err
		}
		if registration.Ref.Kind == host.PointKind {
			points = append(points, registration.Ref)
		}
	}
	return points, nil
}
