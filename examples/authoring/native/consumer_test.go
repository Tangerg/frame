package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func authorContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func authorFiles(t *testing.T) (Configuration, string, document.DocumentRef) {
	t.Helper()
	config := Configuration{SourceDirectory: t.TempDir(), WorkDirectory: t.TempDir()}
	template := []byte("<article>{{content}}</article>")
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, "template.html"), template, 0600))
	config.Template = document.DocumentRef{Path: "template.html", Revision: value.Hash(template)}
	text := []byte("Memo\nHello <world>\n")
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, "memo.txt"), text, 0600))
	return config, t.TempDir(), document.DocumentRef{Path: "memo.txt", Revision: value.Hash(text)}
}

func authorWorkbench(t *testing.T) (Workbench, Configuration, string, document.DocumentRef, context.Context) {
	t.Helper()
	ctx := authorContext(t)
	config, output, reference := authorFiles(t)
	workbench, err := Open(ctx, config, output)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := workbench.Close(authorContext(t)); err != nil {
			t.Error(err)
		}
	})
	return workbench, config, output, reference, ctx
}

func TestWorkbenchCloseKeepsItsOriginalHost(t *testing.T) {
	first, _, _, _, ctx := authorWorkbench(t)
	second, _, _, _, _ := authorWorkbench(t)
	closeFirst := first.Close
	first = second
	testcheck.NoError(t, closeFirst(ctx))
	if _, err := first.Prepare(ctx); err != nil {
		t.Fatalf("closing the first workbench closed the second: %v", err)
	}
}

func authorOwner(t *testing.T) frame.Lifetime {
	t.Helper()
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if _, err := owner.Close(authorContext(t)); err != nil {
			t.Error(err)
		}
	})
	return owner
}

func assertDirectoryEmpty(t *testing.T, path string) {
	t.Helper()
	files, err := os.ReadDir(path)
	if err != nil || len(files) != 0 {
		t.Fatalf("original resource directory is not empty: entries=%d, %v", len(files), err)
	}
}

func TestAuthoredConverterImportsFilesAndReturnsAnOwnedResource(t *testing.T) {
	workbench, config, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	report := view.Report()
	if report.Converted.Source != reference || !strings.Contains(report.Converted.HTML, "HELLO &lt;WORLD&gt;") || len(report.Diagnostics) != 1 || report.Diagnostics[0].Rule != "title" {
		t.Fatalf("authored converter/validators did not run: %+v", report)
	}
	binding := view.Binding()
	if len(binding.Roots) != 3 || len(binding.Units) != 3 {
		t.Fatalf("one capture did not retain the converter, two validators and file import: %+v", binding)
	}
	if err := workbench.Host().Uninstall(ctx, Installation); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("live resource did not retain its providers: %v", err)
	}
	testcheck.NoError(t, view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		if err == nil && string(data) != report.Converted.HTML {
			return errors.New("resource content differs from conversion")
		}
		return err
	}))
	testcheck.NoError(t, view.Close(ctx))
	if err := view.WithReader(ctx, func(context.Context, io.Reader) error { return nil }); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("resource escaped the closed Use: %v", err)
	}
	assertDirectoryEmpty(t, output)
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("closed resource still blocked installation retirement: %v", err)
	}
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	assertDirectoryEmpty(t, config.WorkDirectory)
	t.Log("authored FileReader -> Converter import, two validators, one multi-Point capture, later resource read and original release passed")
}

func TestAuthoredPartialSetupFailureCleansAndCanBeRepaired(t *testing.T) {
	ctx := authorContext(t)
	config, _, _ := authorFiles(t)
	contracts, err := document.NewContracts()
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if _, err := host.Close(authorContext(t)); err != nil {
			t.Error(err)
		}
	})
	testcheck.NoError(t, host.Register(contracts.Files, contracts.Converters, contracts.Validators))
	plugin, err := Plugin(contracts)
	testcheck.NoError(t, err)
	broken := config
	broken.Template.Path = "missing-template.html"
	encoded, err := json.Marshal(broken)
	testcheck.NoError(t, err)
	if _, err := host.Install(ctx, framehost.InstallationConfig{ID: Installation, Plugin: plugin, Configuration: encoded, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: Installation, Release: plugin.Revision(), UnitID: "converter", Export: "uppercase", Contract: contracts.Converters.Ref()}
	if _, err := host.Activate(ctx, root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing template did not fail partial setup: %v", err)
	}
	for _, observed := range host.Observations() {
		if observed.Source.UnitID == "converter" {
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, observed.ID))
		}
	}
	assertDirectoryEmpty(t, config.WorkDirectory)
	snapshot, err := host.Snapshot(ctx, contracts.Converters.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, contracts.Converters)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("partially prepared converter became public: %d candidates, %v", len(candidates), err)
	}
	encoded, err = json.Marshal(config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Replace(ctx, Installation, plugin, encoded))
	testcheck.NoError(t, host.WaitRetired(ctx, Installation))
	if _, err := host.Activate(ctx, root); err != nil {
		t.Fatalf("corrected original configuration did not repair setup: %v", err)
	}
	t.Log("missing template error was located at the authored setup; original workspace was removed before configuration repair and successful reactivation")
}
