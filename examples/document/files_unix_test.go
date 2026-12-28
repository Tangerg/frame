//go:build unix

package document_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestReferenceAndConversionShareTheAdmittedFileRoot(t *testing.T) {
	app, config, ctx := application(t)
	original, _, err := app.Queue(ctx, "original", "hello.md")
	testcheck.NoError(t, err)
	directory := config.DocumentsDirectory
	testcheck.NoError(t, os.Rename(directory, directory+"-original"))
	testcheck.NoError(t, os.Mkdir(directory, 0o700))
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "hello.md"), []byte("# Replacement\n"), 0o600))
	queued, _, err := app.Queue(ctx, "after-move", "hello.md")
	if err != nil || queued.Definition.Source != original.Definition.Source {
		t.Fatalf("reference escaped the original directory: %+v, %v", queued.Definition.Source, err)
	}
	completed, err := app.Run(ctx, queued.Definition.ID)
	if err != nil || completed.State != document.Completed || completed.Result == nil || completed.Result.Converted.Title != "Original" {
		t.Fatalf("conversion did not join the original file authority: %+v, %v", completed, err)
	}
}
