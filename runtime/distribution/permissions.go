package distribution

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
)

const (
	privateDirectoryMode = localfile.PrivateDirectoryMode
	sealedDirectoryMode  = fs.FileMode(0o500)
	privateFileMode      = localfile.PrivateFileMode
	sealedFileMode       = fs.FileMode(0o400)
	ownerExecuteBit      = fs.FileMode(0o100)
	ownerWriteBit        = fs.FileMode(0o200)
	fileExecuteMask      = fs.FileMode(0o111)
	specialFileModes     = fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
)

type treeAdmission uint8

const (
	unsealedTree treeAdmission = iota
	sealedTree
)

// Only a sealed tree has its final permissions.
func (t treeAdmission) checkMode(name string, actual, sealed fs.FileMode) error {
	if t == sealedTree && !modesMatch(actual, sealed) {
		return permissionsChanged(name)
	}
	return nil
}

func permissionsChanged(name string) error {
	return fmt.Errorf("%w: the permissions of %q have changed", ErrIntegrity, name)
}

func (a Artifact) fileMode(admission treeAdmission) fs.FileMode {
	mode := privateFileMode
	if admission == sealedTree {
		mode = sealedFileMode
	}
	if a.Executable {
		mode |= ownerExecuteBit
	}
	return mode
}

func sealReleaseContents(ctx context.Context, root *os.Root, manifest Manifest, limit int) error {
	artifacts := expectArtifacts(manifest)

	type directory struct {
		name     string
		identity fs.FileInfo
	}
	var directories []directory
	err := pathInventory{}.walk(ctx, root, limit, func(name string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			directories = append(directories, directory{name: name, identity: info})
			return nil
		}
		if err := admitFile(name, info.Mode()); err != nil {
			return err
		}
		mode := sealedFileMode
		if !isReleaseMetadata(name) {
			artifact, err := artifacts.take(name)
			if err != nil {
				return err
			}
			mode = artifact.fileMode(sealedTree)
		}
		return sealEntry(root, name, info, mode)
	})
	if err != nil {
		return err
	}
	for _, directory := range directories {
		if err := frame.ContextError(ctx); err != nil {
			return err
		}
		if err := sealEntry(root, directory.name, directory.identity, sealedDirectoryMode); err != nil {
			return err
		}
	}
	return localfile.SyncDirectory(root, ".")
}

func sealEntry(root *os.Root, name string, expected fs.FileInfo, mode fs.FileMode) error {
	file, _, err := openObserved(root, name, expected)
	if err != nil {
		return err
	}
	return errors.Join(sealMode(root, name, file, mode), file.Close())
}
