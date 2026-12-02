// Command buildcheck runs the build/check example engine over standard input
// and prints its snapshot result, optionally applying the formatter patch.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/Tangerg/frame/examples/buildcheck"
	"github.com/Tangerg/frame/internal/boundedio"
)

func main() {
	apply := flag.Bool("apply", false, "apply the selected formatter to the captured revision")
	flag.Parse()
	if err := run(*apply); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const maxInputBytes = 4 << 20

func run(apply bool) error {
	data, err := boundedio.ReadAll(os.Stdin, maxInputBytes)
	if err == boundedio.ErrTooLarge {
		return fmt.Errorf("buildcheck: input exceeds %d bytes", maxInputBytes)
	}
	if err != nil {
		return err
	}
	source := buildcheck.NewSource(string(data))
	engine, err := buildcheck.New(context.Background(), source)
	if err != nil {
		return err
	}
	defer engine.Close(context.Background())
	result, err := engine.Run(context.Background())
	if err != nil {
		return err
	}
	if apply {
		if _, err := source.Apply(result.Patch); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
