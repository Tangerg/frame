package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"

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
	paths := pathInventory{}
	err := paths.walk(ctx, root, limit, func(name string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			directories = append(directories, directory{name: name, identity: info})
			return nil
		}
		mode := sealedFileMode
		if artifact, found := artifacts[name]; found {
			mode = artifact.fileMode(sealedTree)
		} else if !isReleaseMetadata(name) {
			return ErrIntegrity
		}
		return sealEntry(root, name, info, mode)
	})
	if err != nil {
		return err
	}
	// A parent entry cannot stand in for durable child entries or final modes.
	// Reverse preorder seals and syncs every directory after all its descendants.
	for _, directory := range slices.Backward(directories) {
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
