// Command frame creates native author projects, packages and verifies releases,
// generates contract projections from published capability descriptors.
package main

import (
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/contractgen"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		_ = json.MarshalWrite(os.Stderr, struct {
			Version int            `json:"version"`
			Code    diagnosticCode `json:"code"`
			Message string         `json:"message"`
		}{1, classifyDiagnostic(err), err.Error()})
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: expected new, contract, package, inspect or verify", frame.ErrInvalid)
	}
	switch args[0] {
	case "new":
		return runNew(args[1:], os.Stdout)
	case "contract":
		return runContract(args[1:], os.Stdout)
	case "package":
		return runPackage(args[1:], os.Stdout)
	case "inspect":
		return runInspect(args[1:], os.Stdout)
	case "verify":
		return runVerify(args[1:], os.Stdout)
	default:
		return fmt.Errorf("%w: expected new, contract, package, inspect or verify", frame.ErrInvalid)
	}
}

func runContract(args []string, output io.Writer) error {
	if len(args) > 0 && args[0] == "diff" {
		return runContractDiff(args[1:], output)
	}
	flags := flag.NewFlagSet("frame contract", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	feature := flags.String("feature", "", "regular capability descriptor file, or - for stdin")
	out := flags.String("out", ".", "artifact directory; empty writes only requested projections")
	ts := flags.String("ts", "", "TypeScript projection directory")
	goOut := flags.String("go-out", "", "Go projection file")
	goPackage := flags.String("go-package", "", "Go projection package")
	goPrefix := flags.String("go-prefix", "", "Go exported prefix")
	if err := flags.Parse(args); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if flags.NArg() != 0 || *feature == "" {
		return fmt.Errorf("%w: one feature descriptor is required", frame.ErrInvalid)
	}
	config := contractgen.GenerateConfig{Source: *feature, ArtifactDirectory: *out, TypeScriptDirectory: *ts}
	if *goOut != "" {
		config.Go = append(config.Go, contractgen.GoOutput{Path: *goOut, Package: *goPackage, Prefix: *goPrefix})
	}
	return contractgen.Generate(config)
}

func runContractDiff(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("frame contract diff", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	before := flags.String("before", "", "original published capability descriptor")
	after := flags.String("after", "", "candidate capability descriptor")
	if err := flags.Parse(args); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: expected --before and --after", frame.ErrInvalid)
	}
	diff, err := contractgen.CompareFiles(*before, *after)
	if err != nil {
		return err
	}
	return json.MarshalWrite(output, diff)
}
