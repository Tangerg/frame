package browserauthor

import (
	"crypto/sha256"
	"fmt"
	"io"

	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

const (
	MaxModuleBytes      = 16 << 20
	maxDeclarationBytes = 1 << 20
)

type Declaration struct {
	Units []Unit `json:"units"`
}

type Unit struct {
	ID      host.UnitID              `json:"id"`
	Imports []host.ImportDeclaration `json:"imports"`
	Exports []host.ExportDeclaration `json:"exports"`
}

type Artifact struct {
	plugin       host.Plugin
	module       string
	moduleDigest value.Digest
}

func (a Artifact) Release() value.Digest { return a.plugin.Revision() }
func (a Artifact) Plugin() *host.Plugin  { return new(a.plugin) }

func ReadArtifact(declarationPath, modulePath string) (Artifact, error) {
	declaration, err := ReadFile(declarationPath, maxDeclarationBytes)
	if err != nil {
		return Artifact{}, err
	}
	module, err := ReadFile(modulePath, MaxModuleBytes)
	if err != nil {
		return Artifact{}, err
	}
	var declared Declaration
	if err := value.DecodeValue(declaration, &declared, "author declaration"); err != nil {
		return Artifact{}, err
	}
	units := make([]host.Unit, len(declared.Units))
	for index, unit := range declared.Units {
		units[index] = host.Unit{Declaration: host.UnitDeclaration{
			ID: unit.ID, Profile: host.BrowserJS, Imports: unit.Imports, Exports: unit.Exports,
		}}
	}
	digest := sha256.New()
	_, _ = digest.Write(declaration)
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write(module)
	plugin, err := host.Define(host.Definition{Revision: value.DigestOf([sha256.Size]byte(digest.Sum(nil))), Units: units})
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{plugin: *plugin, module: string(module), moduleDigest: value.Hash(module)}, nil
}

func ReadFile(path string, limit int64) ([]byte, error) {
	file, err := localfile.OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, err
}
