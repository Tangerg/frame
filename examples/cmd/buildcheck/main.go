package main

import (
	"context"
	jsonv1 "encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Tangerg/frame/examples/buildcheck"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const maxInputBytes = 4 << 20

func run() error {
	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxInputBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxInputBytes {
		return fmt.Errorf("buildcheck: the input has more than %d bytes", maxInputBytes)
	}
	engine, err := buildcheck.New(context.Background(), buildcheck.NewSource(string(data)))
	if err != nil {
		return err
	}
	defer engine.Close(context.Background())
	result, err := engine.Run(context.Background())
	if err != nil {
		return err
	}
	return jsonv1.NewEncoder(os.Stdout).Encode(result)
}
