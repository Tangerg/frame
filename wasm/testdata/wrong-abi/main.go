package main

//go:wasmimport wasi_snapshot_preview1 fd_sync
func syncFile()

func main() {
	syncFile()
}
