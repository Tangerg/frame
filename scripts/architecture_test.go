package main

import (
	"bytes"
	"go/ast"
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

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
	"golang.org/x/mod/modfile"
)

func TestArchitecture(t *testing.T) {
	t.Chdir("..")
	manifest, err := os.ReadFile("go.mod")
	testcheck.NoError(t, err)
	module := modfile.ModulePath(manifest)
	if module == "" {
		t.Fatal("go.mod does not declare a module")
	}

	files := token.NewFileSet()
	for _, path := range goSources(t) {
		source, err := os.ReadFile(path)
		testcheck.NoError(t, err)
		file, err := parser.ParseFile(files, path, source, parser.ImportsOnly)
		testcheck.NoError(t, err)
		dir := filepath.ToSlash(filepath.Dir(path))
		test := strings.HasSuffix(path, "_test.go")
		if !test && file.Name.Name != "main" && !withinPackage(dir, "sdk/go") && !withinPackage(dir, "internal") && !withinPackage(dir, "examples") {
			t.Errorf("%s: importable framework code belongs in sdk/go or internal", path)
		}
		if !test && dir != "internal/localfile" && bytes.Contains(source, []byte(".Flock(")) {
			t.Errorf("%s: exclusive authority locks belong to internal/localfile", path)
		}
		if !test && dir != "sdk/go" && sharedCategory.Match(source) {
			t.Errorf("%s: invalid and capacity categories belong to frame.ErrInvalid and frame.ErrCapacity", path)
		}
		for _, imported := range file.Imports {
			target, err := strconv.Unquote(imported.Path.Value)
			testcheck.NoError(t, err)
			if rule := importViolation(module, dir, target, test); rule != "" {
				t.Errorf("%s imports %s: %s", files.Position(imported.Pos()), target, rule)
			}
		}
	}
}

// goSources lists the module's Go files outside generated, vendored and
// fixture trees.
func goSources(t *testing.T) []string {
	t.Helper()
	var sources []string
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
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
		if strings.HasSuffix(path, ".go") {
			sources = append(sources, path)
		}
		return nil
	})
	testcheck.NoError(t, err)
	return sources
}

// Go cannot enumerate a type's constants, so a JSONSchemaEnum list is a second
// copy of the vocabulary. It must name exactly those constants, or a new
// member would be refused by every schema and generated client.
func TestSchemaEnumsNameEveryConstant(t *testing.T) {
	t.Chdir("..")
	type enumType struct{ dir, name string }
	declared := map[enumType][]string{}
	listed := map[enumType][]string{}
	files := token.NewFileSet()
	for _, path := range goSources(t) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, 0)
		testcheck.NoError(t, err)
		dir := filepath.Dir(path)
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.CONST {
					continue
				}
				for _, spec := range decl.Specs {
					constant := spec.(*ast.ValueSpec)
					if typ, ok := constant.Type.(*ast.Ident); ok {
						for _, name := range constant.Names {
							declared[enumType{dir, typ.Name}] = append(declared[enumType{dir, typ.Name}], name.Name)
						}
					}
				}
			case *ast.FuncDecl:
				if decl.Name.Name != "JSONSchemaEnum" || decl.Recv == nil {
					continue
				}
				receiver, ok := decl.Recv.List[0].Type.(*ast.Ident)
				if !ok {
					continue
				}
				key := enumType{dir, receiver.Name}
				listed[key] = []string{}
				ast.Inspect(decl.Body, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.BasicLit:
						t.Errorf("%s: %s lists a literal; list its constants", files.Position(node.Pos()), receiver.Name)
					case *ast.CallExpr:
						if conversion, ok := node.Fun.(*ast.Ident); ok && conversion.Name == "string" && len(node.Args) == 1 {
							if member, ok := node.Args[0].(*ast.Ident); ok {
								listed[key] = append(listed[key], member.Name)
							}
						}
					}
					return true
				})
			}
		}
	}
	for key, members := range listed {
		want := slices.Sorted(slices.Values(declared[key]))
		got := slices.Sorted(slices.Values(members))
		if !slices.Equal(got, want) {
			t.Errorf("%s/%s JSONSchemaEnum lists %v; its constants are %v", key.dir, key.name, got, want)
		}
	}
}

// go test -run accepts a pattern that matches nothing, so a renamed test would
// silently drop out of the platform jobs that select it by name.
func TestWorkflowsSelectExistingTests(t *testing.T) {
	t.Chdir("..")
	defined := map[string]bool{}
	for _, path := range goSources(t) {
		if !strings.HasSuffix(path, "_test.go") {
			continue
		}
		source, err := os.ReadFile(path)
		testcheck.NoError(t, err)
		for _, match := range testFunction.FindAllSubmatch(source, -1) {
			defined[string(match[1])] = true
		}
	}
	workflows, err := filepath.Glob(".github/workflows/*.yml")
	testcheck.NoError(t, err)
	selections := 0
	for _, workflow := range workflows {
		source, err := os.ReadFile(workflow)
		testcheck.NoError(t, err)
		for _, match := range selectedTests.FindAllSubmatch(source, -1) {
			for name := range strings.SplitSeq(string(match[1]), "|") {
				selections++
				if !defined[name] {
					t.Errorf("%s selects missing test %s", workflow, name)
				}
			}
		}
	}
	if selections == 0 {
		t.Fatal("no workflow selects a test by name; update the selection pattern")
	}
}

var (
	testFunction  = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	selectedTests = regexp.MustCompile(`-run '\^\(?([A-Za-z0-9_|]+)\)?\$'`)
)

var sharedCategory = regexp.MustCompile(`(?m)^\s*(var\s+)?Err(Invalid|Capacity)\s*=`)

var ownerDependencies = map[string][]string{
	"sdk/go":                {"sdk/go/value"},
	"sdk/go/browser":        {"sdk/go", "sdk/go/host", "sdk/go/sqlite", "sdk/go/value", "internal/tsliteral"},
	"sdk/go/browser/author": {"sdk/go", "sdk/go/browser", "sdk/go/distribution", "sdk/go/host", "sdk/go/value", "internal/localfile"},
	"sdk/go/value":          {},
	"sdk/go/call":           {"sdk/go", "sdk/go/value"},
	"sdk/go/contractgen":    {"sdk/go", "sdk/go/value", "internal/boundedio", "internal/localfile", "internal/tsliteral"},
	"sdk/go/distribution":   {"sdk/go", "sdk/go/host", "sdk/go/value", "internal/boundedio", "internal/localfile"},
	"sdk/go/host":           {"sdk/go", "sdk/go/value"},
	"internal/boundedio":    {"sdk/go"},
	"internal/localfile":    {"internal/boundedio"},
	"sdk/go/retirement":     {"sdk/go", "sdk/go/host", "sdk/go/sqlite", "sdk/go/value"},
	"internal/tsliteral":    {},
	"sdk/go/process":        {"sdk/go", "sdk/go/host", "sdk/go/value", "internal/boundedio"},
	"sdk/go/managed":        {"sdk/go", "sdk/go/distribution", "sdk/go/host", "internal/runner", "sdk/go/process", "sdk/go/value"},
	"sdk/go/mcp":            {"sdk/go", "sdk/go/distribution", "sdk/go/host", "sdk/go/process", "sdk/go/value"},
	"internal/runner":       {"sdk/go", "sdk/go/value", "internal/boundedio", "internal/localfile"},
	"sdk/go/remote":         {"sdk/go", "sdk/go/distribution", "sdk/go/host", "sdk/go/process", "sdk/go/value"},
	"sdk/go/sqlite":         {"sdk/go", "sdk/go/host", "sdk/go/value", "internal/localfile"},
	"sdk/go/wasm":           {"sdk/go", "sdk/go/distribution", "sdk/go/host", "sdk/go/value"},
}

func withinPackage(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

func importViolation(module, dir, target string, test bool) string {
	switch {
	case withinPackage(target, "github.com/Tangerg/flame"), withinPackage(target, "github.com/Tangerg/qimu"):
		return "Frame is independent of its consumers and former framework"
	case strings.HasPrefix(target, "github.com/modelcontextprotocol/"), strings.HasPrefix(target, "github.com/Tangerg/go-sdk/"):
		if !withinPackage(dir, "sdk/go/mcp") {
			return "the MCP SDK belongs to its adapter"
		}
	case target == module+"/sdk/go/mcp":
		if !withinPackage(dir, "sdk/go/mcp") && !withinPackage(dir, "examples") {
			return "MCP is an optional adapter"
		}
	}
	if test {
		return ""
	}
	// Credential signing is HMAC, not a content digest.
	if target == "crypto/sha256" && dir != "sdk/go/value" && dir != "sdk/go/browser" {
		return "content digests belong to value.Digest"
	}

	dependency, local := strings.CutPrefix(target, module+"/")
	if target == module {
		dependency, local = ".", true
	}
	if local {
		if withinPackage(dependency, "examples") && !withinPackage(dir, "examples") {
			return "framework packages and installed tools cannot depend on example applications"
		}
		// An example is copied out of this module; it can rely only on what a
		// consumer can import.
		if withinPackage(dir, "examples") && withinPackage(dependency, "internal") {
			return "examples use only Frame's public packages"
		}
		if allowed, governed := ownerDependencies[dir]; governed && !slices.Contains(allowed, dependency) {
			return "dependency crosses the owner's boundary"
		}
	}
	if (dir == "sdk/go/value" || dir == "sdk/go/call") && outsidePureValues(target) {
		return "external I/O belongs to an execution or storage boundary"
	}
	return ""
}

func outsidePureValues(target string) bool {
	return withinPackage(target, "os") || withinPackage(target, "io/fs") || target == "database/sql" ||
		withinPackage(target, "net") && target != "net/url" && target != "net/netip"
}

func projectionDirectory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, path := range []string{"sdk/go/browser", "cmd/frame", "sdk/python/src/frame_sdk", "sdk/typescript/src/node"} {
		testcheck.NoError(t, os.MkdirAll(filepath.Join(root, path), localfile.PublicDirectoryMode))
	}
	for _, path := range []string{"sdk/typescript/package.json", "go.mod"} {
		data, err := os.ReadFile(filepath.Join("..", path))
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.WriteFile(filepath.Join(root, path), data, localfile.PublicFileMode))
	}
	return root
}

func TestGenerationPreservesPreviousHardLinks(t *testing.T) {
	root := projectionDirectory(t)
	previous := filepath.Join(root, "previous.ts")
	testcheck.NoError(t, os.WriteFile(previous, []byte("previous protocol"), localfile.PublicFileMode))
	target := filepath.Join(root, "sdk/typescript/src/protocol.generated.ts")
	testcheck.NoError(t, os.Link(previous, target))
	testcheck.NoError(t, generate(root))
	data, err := os.ReadFile(previous)
	if err != nil || string(data) != "previous protocol" {
		t.Fatalf("generation changed the previous file through its hard link: %v", err)
	}
	data, err = os.ReadFile(target)
	if err != nil || string(data) == "previous protocol" {
		t.Fatalf("generation did not publish the new protocol: %v", err)
	}
}

func TestGenerationRejectsSymlinkTargets(t *testing.T) {
	root := projectionDirectory(t)
	previous := filepath.Join(root, "unrelated.ts")
	testcheck.NoError(t, os.WriteFile(previous, []byte("unrelated source"), localfile.PublicFileMode))
	target := filepath.Join(root, "sdk/typescript/src/protocol.generated.ts")
	testcheck.NoError(t, os.Symlink(previous, target))
	testcheck.ErrorIs(t, generate(root), os.ErrInvalid, "generation admitted a symlink target")
	data, err := os.ReadFile(previous)
	if err != nil || string(data) != "unrelated source" {
		t.Fatalf("generation changed unrelated source: %q, %v", data, err)
	}
}
