package frame_test

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

func TestArchitecture(t *testing.T) {
	manifest, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	module := modfile.ModulePath(manifest)
	if module == "" {
		t.Fatal("go.mod does not declare a module")
	}

	files := token.NewFileSet()
	err = filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "testdata", "dist", "out":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(files, path, source, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		test := strings.HasSuffix(path, "_test.go")
		if !test && dir != "internal/localfile" && bytes.Contains(source, []byte(".Flock(")) {
			t.Errorf("%s: exclusive authority locks belong to internal/localfile", path)
		}
		if !test && dir != "." && sharedCategory.Match(source) {
			t.Errorf("%s: invalid and capacity categories belong to frame.ErrInvalid and frame.ErrCapacity", path)
		}
		for _, imported := range file.Imports {
			target, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return err
			}
			if rule := importViolation(module, dir, target, test); rule != "" {
				t.Errorf("%s imports %s: %s", files.Position(imported.Pos()), target, rule)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var sharedCategory = regexp.MustCompile(`(?m)^\s*(var\s+)?Err(Invalid|Capacity)\s*=`)

var ownerDependencies = map[string][]string{
	".":                          {"value"},
	"browser":                    {".", "host", "sqlite", "value", "internal/tsliteral"},
	"value":                      {},
	"call":                       {".", "value"},
	"contractgen":                {".", "value", "internal/boundedio", "internal/localfile", "internal/tsliteral"},
	"distribution":               {".", "host", "value", "internal/boundedio", "internal/localfile"},
	"examples/authoring/browser": {"browser", "host", "value", "internal/localfile"},
	"host":                       {".", "value"},
	"internal/boundedio":         {"."},
	"internal/localfile":         {"internal/boundedio"},
	"internal/retirement":        {".", "host", "sqlite", "value"},
	"internal/tsliteral":         {},
	"internal/workbenchhttp":     {},
	"process":                    {".", "distribution", "host", "process/runner", "sqlite", "value"},
	"process/mcp":                {".", "distribution", "host", "process", "value"},
	"process/runner":             {".", "value", "internal/boundedio", "internal/localfile"},
	"remote":                     {".", "distribution", "host", "process", "value"},
	"sqlite":                     {".", "host", "value", "internal/localfile"},
	"wasm":                       {".", "distribution", "host", "value"},
}

func withinPackage(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

func importViolation(module, dir, target string, test bool) string {
	switch {
	case withinPackage(target, "github.com/Tangerg/flame"), withinPackage(target, "github.com/Tangerg/qimu"):
		return "Frame is independent of its consumers and former framework"
	case strings.HasPrefix(target, "github.com/modelcontextprotocol/"), strings.HasPrefix(target, "github.com/Tangerg/go-sdk/"):
		if !withinPackage(dir, "process/mcp") {
			return "the MCP SDK belongs to its adapter"
		}
	case target == module+"/process/mcp":
		if !withinPackage(dir, "process/mcp") && !withinPackage(dir, "examples") && !withinPackage(dir, "conformance") {
			return "MCP is an optional adapter"
		}
	}
	if test {
		return ""
	}
	// Credential signing is HMAC, not a content digest.
	if target == "crypto/sha256" && dir != "value" && dir != "browser" {
		return "content digests belong to value.Digest"
	}

	dependency, local := strings.CutPrefix(target, module+"/")
	if target == module {
		dependency, local = ".", true
	}
	if local {
		if withinPackage(dependency, "examples") && !withinPackage(dir, "examples") && !withinPackage(dir, "cmd") {
			return "only examples and commands compose example applications"
		}
		if allowed, governed := ownerDependencies[dir]; governed && !slices.Contains(allowed, dependency) {
			return "dependency crosses the owner's boundary"
		}
	}
	if (dir == "value" || dir == "call") && outsidePureValues(target) {
		return "external I/O belongs to an execution or storage boundary"
	}
	return ""
}

func outsidePureValues(target string) bool {
	return withinPackage(target, "os") || withinPackage(target, "io/fs") || target == "database/sql" ||
		withinPackage(target, "net") && target != "net/url" && target != "net/netip"
}
