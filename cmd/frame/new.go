package main

import (
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/examples/authoring/native"
	"github.com/Tangerg/frame/internal/localfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

func runNew(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("frame new", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	destination := flags.String("out", "", "new project directory; must not exist")
	projectModule := flags.String("module", "", "new project's Go module path")
	version := flags.String("version", artifactVersion, "public Frame v0 module version")
	if err := flags.Parse(args); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if flags.NArg() != 0 || *destination == "" {
		return fmt.Errorf("%w: provide --out, --module (domain/path), and a v0 module version", frame.ErrInvalid)
	}
	if err := module.CheckPath(*projectModule); err != nil {
		return fmt.Errorf("%w: project module: %w", frame.ErrInvalid, err)
	}
	if *projectModule == artifactModule {
		return fmt.Errorf("%w: the project module must differ from Frame's module", frame.ErrInvalid)
	}
	if semver.Canonical(*version) != *version || semver.Major(*version) != "v0" {
		return fmt.Errorf("%w: Frame requires a canonical v0 module version", frame.ErrInvalid)
	}
	template := native.Template()
	entries, err := fs.ReadDir(template, ".")
	if err != nil {
		return err
	}
	// Refuse existing directories, including symlinks. Partial creation errors
	// are reported without recursively deleting a path the author may now use.
	if err := os.Mkdir(*destination, localfile.PublicDirectoryMode); err != nil {
		return err
	}
	root, err := os.OpenRoot(*destination)
	if err != nil {
		return err
	}
	defer root.Close()
	write := func(name string, data []byte) error {
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, localfile.PublicFileMode)
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := fs.ReadFile(template, entry.Name())
		if err != nil {
			return err
		}
		if err := write(entry.Name(), data); err != nil {
			return err
		}
	}
	moduleFile := fmt.Appendf(nil, "module %s\n\ngo %s\n\nrequire %s %s\n", *projectModule, artifactGoVersion, artifactModule, *version)
	if err := write("go.mod", moduleFile); err != nil {
		return err
	}
	readme, err := fs.ReadFile(template, "project/README.md")
	if err != nil {
		return err
	}
	if err := write("README.md", readme); err != nil {
		return err
	}
	return json.MarshalWrite(output, struct {
		Directory    string `json:"directory"`
		Module       string `json:"module"`
		FrameVersion string `json:"frameVersion"`
	}{*destination, *projectModule, *version})
}
