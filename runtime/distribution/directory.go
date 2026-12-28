package distribution

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
)

func (p pathInventory) walk(ctx context.Context, root *os.Root, limit int, visit func(string, fs.DirEntry) error) error {
	identity, err := root.Stat(".")
	if err != nil {
		return err
	}
	return p.walkDirectory(ctx, root, ".", identity, limit, visit)
}

func (p pathInventory) walkDirectory(ctx context.Context, root *os.Root, name string, identity fs.FileInfo, limit int, visit func(string, fs.DirEntry) error) error {
	entries, err := p.readDirectory(ctx, root, name, identity, limit)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := frame.ContextError(ctx); err != nil {
			return err
		}
		child := path.Join(name, entry.Name())
		if err := visit(child, entry); err != nil {
			return err
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if err := p.walkDirectory(ctx, root, child, info, limit, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p pathInventory) readDirectory(ctx context.Context, root *os.Root, name string, identity fs.FileInfo, limit int) (_ []fs.DirEntry, err error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	file, _, err := openObserved(root, name, identity)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return p.readEntries(ctx, file, name, limit)
}

func (p pathInventory) readEntries(ctx context.Context, directory fs.ReadDirFile, parent string, limit int) ([]fs.DirEntry, error) {
	var admitted []fs.DirEntry
	for {
		if err := frame.ContextError(ctx); err != nil {
			return nil, err
		}
		batchSize := max(1, min(directoryReadBatch, limit-len(p)))
		entries, readErr := directory.ReadDir(batchSize)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		for _, entry := range entries {
			kind := fileEntry
			if entry.IsDir() {
				kind = directoryEntry
			}
			if err := p.admitBounded(path.Join(parent, entry.Name()), kind, limit); err != nil {
				return nil, err
			}
			admitted = append(admitted, entry)
		}
		if errors.Is(readErr, io.EOF) {
			slices.SortFunc(admitted, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			return admitted, nil
		}
	}
}
