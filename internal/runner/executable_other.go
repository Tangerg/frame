//go:build !linux

package runner

import "os"

func closeExecutable(_ *os.Root, _ string, writer *os.File) error {
	return writer.Close()
}
