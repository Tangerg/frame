package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/localfile"
)

type temporaryDirectory struct {
	owner      *localfile.TemporaryDirectory
	releaseErr error
}

// OpenTemporary starts one in-process authority that owns its temporary journal.
func OpenTemporary(stderr *os.File) (_ *Server, _ *Client, returned error) {
	directory, err := localfile.NewTemporaryDirectory("", "frame-runner-")
	if err != nil {
		return nil, nil, err
	}
	server, err := Open(Config{Directory: directory.Path(), Stderr: stderr})
	if err != nil {
		return nil, nil, errors.Join(err, directory.Remove())
	}
	server.temporary = &temporaryDirectory{owner: directory}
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
