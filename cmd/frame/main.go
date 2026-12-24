// Command frame creates plugin projects, packages and verifies releases, and
// generates contract bindings.
package main

import (
	"encoding/json/jsontext"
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
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		_ = writeJSON(os.Stderr, struct {
			Version int            `json:"version"`
			Code    diagnosticCode `json:"code"`
			Message string         `json:"message"`
		}{1, classifyDiagnostic(err), err.Error()})
		os.Exit(1)
	}
}

func writeJSON(output io.Writer, report any) error {
	return json.MarshalEncode(jsontext.NewEncoder(output), report)
}

func run(args []string) error {
	if len(args) == 0 {
		return errUnknownCommand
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
		return errUnknownCommand
	}
}

var errUnknownCommand = fmt.Errorf("%w: the command is new, contract, package, inspect or verify", frame.ErrInvalid)

func parseFlags(flags *flag.FlagSet, args []string, output io.Writer) error {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(output)
		flags.Usage()
		return err
	}
	if err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	return nil
}

func runContract(args []string, output io.Writer) error {
	if len(args) > 0 && args[0] == "diff" {
		return runContractDiff(args[1:], output)
	}
	flags := flag.NewFlagSet("frame contract", flag.ContinueOnError)
	feature := flags.String("feature", "", "contract descriptor, or - for standard input")
	out := flags.String("out", ".", "directory for the contract and its documentation, or \"\" for neither")
	ts := flags.String("ts", "", "directory for the TypeScript code")
	goOut := flags.String("go-out", "", "file for the Go code")
	goPackage := flags.String("go-package", "", "package of the Go code")
	goPrefix := flags.String("go-prefix", "", "prefix of the Go names")
	if err := parseFlags(flags, args, output); err != nil {
		return err
	}
	if flags.NArg() != 0 || *feature == "" {
		return fmt.Errorf("%w: provide --feature and no extra arguments", frame.ErrInvalid)
	}
	config := contractgen.GenerateConfig{Source: *feature, ArtifactDirectory: *out, TypeScriptDirectory: *ts}
	if *goOut != "" {
		config.Go = append(config.Go, contractgen.GoOutput{Path: *goOut, Package: *goPackage, Prefix: *goPrefix})
	}
	return contractgen.Generate(config)
}

func runContractDiff(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("frame contract diff", flag.ContinueOnError)
	before := flags.String("before", "", "published contract descriptor")
	after := flags.String("after", "", "changed contract descriptor")
	if err := parseFlags(flags, args, output); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("%w: provide --before and --after and no extra arguments", frame.ErrInvalid)
	}
	diff, err := contractgen.CompareFiles(*before, *after)
	if err != nil {
		return err
	}
	return writeJSON(output, diff)
}
