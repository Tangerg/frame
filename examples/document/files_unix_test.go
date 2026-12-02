//go:build unix

package document_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/examples/document"
)

func TestReferenceAndConversionShareTheAdmittedFileRoot(t *testing.T) {
	app, config, ctx := application(t)
	original, _, err := app.Queue(ctx, "original", "hello.md")
	if err != nil {
		t.Fatal(err)
	}
	directory := config.DocumentsDirectory
	if err := os.Rename(directory, directory+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "hello.md"), []byte("# Replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	queued, _, err := app.Queue(ctx, "after-move", "hello.md")
	if err != nil || queued.Definition.Source != original.Definition.Source {
		t.Fatalf("reference escaped the original directory: %+v, %v", queued.Definition.Source, err)
	}
	completed, err := app.Run(ctx, queued.Definition.ID)
	if err != nil || completed.State != document.Completed || completed.Result == nil || completed.Result.Converted.Title != "Original" {
		t.Fatalf("conversion did not join the original file authority: %+v, %v", completed, err)
	}
}
