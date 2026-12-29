package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestArchitecture(t *testing.T) {
	files := token.NewFileSet()
	err := fs.WalkDir(os.DirFS("."), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "testdata", "vendor"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		checkGoBoundaries(t, files, name, file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// main composes the domains and adapters. These are permitted direct edges.
// Go itself rejects import cycles.
func checkGoBoundaries(t *testing.T, files *token.FileSet, name string, file *ast.File) {
	const module = "gpt-load-monitor/"
	edges := map[string][]string{
		"period":       {},
		"usage":        {"period"},
		"subscription": {"period", "usage"},
		"fastmode":     {"jsondoc", "subscription"},
		"detection":    {"period"},
		"jsondoc":      {},
		"gptload":      {"jsondoc", "period", "subscription", "usage"},
		"fingerprint":  {"detection"},
	}
	dir := path.Dir(name)
	layer, internal := strings.CutPrefix(dir, "internal/")
	allowed, declared := edges[layer]
	if internal && !declared {
		t.Errorf("%s: declare the dependency direction of internal/%s", name, layer)
	}
	domain := internal && layer != "gptload" && layer != "fingerprint"
	imports := make(map[string]string)
	for _, spec := range file.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		alias := path.Base(pkg)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		imports[alias] = pkg
		if alias == "." {
			t.Errorf("%s: dot import hides the owner of %s", files.Position(spec.Pos()), pkg)
		}
		if dep, local := strings.CutPrefix(pkg, module); internal && local {
			if !strings.HasPrefix(dep, "internal/") || !slices.Contains(allowed, strings.TrimPrefix(dep, "internal/")) {
				t.Errorf("%s: forbidden dependency %s → %s", files.Position(spec.Pos()), layer, dep)
			}
		}
		if strings.HasPrefix(pkg, "github.com/Ikaleio/dubias/") && dir != "internal/fingerprint" {
			t.Errorf("%s: only internal/fingerprint may import the probe SDK", files.Position(spec.Pos()))
		}
		root, _, _ := strings.Cut(pkg, "/")
		if domain && slices.Contains([]string{"net", "os", "syscall", "database", "log"}, root) {
			t.Errorf("%s: keep external I/O and adapters out of %s", files.Position(spec.Pos()), layer)
		}
	}
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		inRoutes := name == "api.go" && fn != nil && fn.Name.Name == "apiRoutes"
		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				// main may pass the environment reader to the parser, never
				// read its own settings.
				if call, ok := node.Fun.(*ast.Ident); ok && name == "main.go" && call.Name == "loadConfig" && len(node.Args) == 1 {
					if reader, ok := node.Args[0].(*ast.SelectorExpr); ok && reader.Sel.Name == "Getenv" {
						return false
					}
				}
			case *ast.SelectorExpr:
				id, ok := node.X.(*ast.Ident)
				if !ok {
					return true
				}
				pkg, member := imports[id.Name], node.Sel.Name
				if (pkg == "os" || pkg == "syscall") && slices.Contains([]string{"Getenv", "Environ", "LookupEnv", "ExpandEnv"}, member) {
					t.Errorf("%s: inject process configuration through loadConfig", files.Position(node.Pos()))
				}
				if domain && pkg == "time" && member == "Now" {
					t.Errorf("%s: pass the observation time into domain rules", files.Position(node.Pos()))
				}
			case *ast.BasicLit:
				if node.Kind != token.STRING || dir == "internal/gptload" {
					return true
				}
				value, _ := strconv.Unquote(node.Value)
				if strings.EqualFold(value, "Authorization") {
					t.Errorf("%s: management authentication belongs in internal/gptload", files.Position(node.Pos()))
				}
				_, route, _ := strings.Cut(value, " ")
				if !inRoutes && (strings.HasPrefix(value, "/api/") || strings.HasPrefix(route, "/api/")) {
					t.Errorf("%s: register dashboard endpoints in apiRoutes and management paths in internal/gptload", files.Position(node.Pos()))
				}
			}
			return true
		})
	}
}
