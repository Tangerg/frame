package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

type temporaryDirectory struct {
	original   os.FileInfo
	releaseErr error
}

// OpenTemporary starts one in-process authority that owns its temporary journal.
func OpenTemporary(stderr *os.File) (_ *Server, _ *Client, returned error) {
	directory, err := os.MkdirTemp("", "frame-runner-")
	if err != nil {
		return nil, nil, err
	}
	file, err := os.Open(directory)
	if err != nil {
		return nil, nil, errors.Join(err, os.Remove(directory))
	}
	original, statErr := file.Stat()
	if err := errors.Join(statErr, file.Close()); err != nil {
		return nil, nil, errors.Join(err, os.Remove(directory))
	}
	temporary := &temporaryDirectory{original: original}
	server, err := Open(Config{Directory: directory, Stderr: stderr})
	if err != nil {
		return nil, nil, errors.Join(err, temporary.remove(directory))
	}
	server.temporary = temporary
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, server.Close())
		}
	}()
	endpoint := filepath.Join(server.config.Directory, "control")
	client, err := NewClient(endpoint)
	if err != nil {
		return nil, nil, err
	}
	listener, err := server.Listen(endpoint)
	if err != nil {
		return nil, nil, err
	}
	ctx, owned, err := server.admitServe(context.Background(), listener)
	if err != nil {
		return nil, nil, err
	}
	go func() { _ = server.serve(ctx, owned) }()
	return server, client, nil
}

func (d *temporaryDirectory) remove(path string) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(d.original, current) {
		return errors.New("runner: temporary journal path no longer names its original directory")
	}
	return os.RemoveAll(path)
}
