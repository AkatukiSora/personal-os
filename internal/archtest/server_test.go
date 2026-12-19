package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// walkProductionGo parses every non-test Go file of the main module and calls
// visit with its path relative to the module root. Other modules, such as an
// experiment, are skipped.
func walkProductionGo(t *testing.T, visit func(relative string, file *ast.File)) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(file, "go.mod")); err == nil && file != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Errorf("%s: parse: %v", file, err)
			return nil
		}
		relative, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(relative), parsed)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// httpServerUses counts the net/http servers a file starts and returns the
// ones that would write their errors through the standard logger: a Server
// value built without ErrorLog, new(http.Server), and the package-level
// helpers that build such a server themselves. It guards against an accidental
// bypass; it does not follow a Server that is built elsewhere and passed in.
func httpServerUses(file *ast.File) (servers int, unlogged []string) {
	local := ""
	for _, spec := range file.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err == nil && importPath == "net/http" {
			local = path.Base(importPath)
			if spec.Name != nil {
				local = spec.Name.Name
			}
		}
	}
	if local == "" {
		return 0, nil
	}
	isServerType := func(expr ast.Expr) bool {
		selector, ok := expr.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		return ok && pkg.Name == local && selector.Sel.Name == "Server"
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if !isServerType(node.Type) {
				return true
			}
			servers++
			logged := false
			for _, element := range node.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "ErrorLog" {
						logged = true
					}
				}
			}
			if !logged {
				unlogged = append(unlogged, "http.Server without ErrorLog")
			}
		case *ast.CallExpr:
			if builtin, ok := node.Fun.(*ast.Ident); ok && builtin.Name == "new" && len(node.Args) == 1 && isServerType(node.Args[0]) {
				servers++
				unlogged = append(unlogged, "new(http.Server)")
			}
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == local {
					switch selector.Sel.Name {
					case "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS":
						servers++
						unlogged = append(unlogged, "http."+selector.Sel.Name)
					}
				}
			}
		}
		return true
	})
	return servers, unlogged
}

// Contract: docs/security.md / no-secret-in-logs; logging-spec §3.4 / http.Server.ErrorLog.
// Why: net/http writes a panic's value and stack, peer addresses, and accept errors through a server's ErrorLog, which defaults to the standard logger on stderr. The access log recovers handler panics, so an ordinary request never reaches it and only the construction shows which logger is in use.
// Risk: A server built without ErrorLog would print panic values and stacks that carry tokens or private text to stderr, outside the typed log, the first time a handler outside the access log's recovery fails.
func TestEveryHTTPServerWritesItsErrorsThroughDiagnostics(t *testing.T) {
	servers := 0
	walkProductionGo(t, func(relative string, file *ast.File) {
		count, unlogged := httpServerUses(file)
		servers += count
		for _, use := range unlogged {
			t.Errorf("%s: %s; set ErrorLog to Logger.ServerErrorLog", relative, use)
		}
	})
	if servers == 0 {
		t.Error("no http.Server was found, so this guard watches nothing; update it if serve moved")
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: The guard is worthless if it misses a server built another way or passes one that is only named like the right thing.
// Risk: A guard that passes a server with the default logger gives false assurance that panic text stays out of stderr.
func TestHTTPServerGuardDetectsServersWithTheDefaultLogger(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		servers  int
		unlogged int
	}{
		{"literal with ErrorLog", `import "net/http"; var s = &http.Server{Handler: nil, ErrorLog: logger}`, 1, 0},
		{"literal without ErrorLog", `import "net/http"; var s = &http.Server{Handler: nil}`, 1, 1},
		{"aliased import", `import h "net/http"; var s = &h.Server{}`, 1, 1},
		{"new", `import "net/http"; var s = new(http.Server)`, 1, 1},
		{"package-level helper", `import "net/http"; func f() { _ = http.ListenAndServe(":0", nil) }`, 1, 1},
		{"another package's Server", `import "example.test/other"; var s = &other.Server{}`, 0, 0},
		{"no net/http import", `var s = &Server{}`, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "case.go", "package p\n"+tc.src, 0)
			if err != nil {
				t.Fatal(err)
			}
			servers, unlogged := httpServerUses(file)
			if servers != tc.servers || len(unlogged) != tc.unlogged {
				t.Fatalf("httpServerUses = %d servers, %d unlogged, want %d and %d", servers, len(unlogged), tc.servers, tc.unlogged)
			}
		})
	}
}
