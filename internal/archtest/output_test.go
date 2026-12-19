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

// directOutput is one place where production code can write a process log or
// stream without going through internal/diagnostics.
type directOutput struct {
	function string // enclosing function; empty for imports and package-level code
	what     string
}

// outputExceptions lists the only production code allowed to write directly.
// An entry with no function covers its whole file. An exception that matches
// nothing fails the test, so a removed write cannot leave a stale permission.
var outputExceptions = []struct {
	file     string
	function string
	why      string
}{
	{"internal/diagnostics/logger.go", "", "the log/slog sink that every other package must use"},
	{"cmd/personal-os/main.go", "main", "the existing -version output and migrations export usage and error text"},
	{"internal/source/application/fetcher.go", "", "legacy log.Print calls that the fetcher diagnostics change replaces; delete this entry with them"},
}

// findDirectOutput reports imports of log and log/slog, uses of os.Stdout and
// os.Stderr under any import name (which covers fmt.Fprint* and Write on
// them), fmt.Print*, and the print/println builtins. It guards against
// accidental bypasses; it is not a verifier for adversarial code.
func findDirectOutput(file *ast.File) []directOutput {
	var found []directOutput
	local := map[string]string{} // import name -> path, for os and fmt
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch importPath {
		case "log", "log/slog":
			found = append(found, directOutput{what: "imports " + importPath})
		case "os", "fmt":
			if name == "." {
				found = append(found, directOutput{what: "dot-imports " + importPath})
			}
			local[name] = importPath
		}
	}
	declared := map[string]bool{} // top-level functions that could shadow a builtin
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil {
			declared[function.Name.Name] = true
		}
	}
	inspect := func(function string, root ast.Node) {
		ast.Inspect(root, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := node.X.(*ast.Ident); ok && local[pkg.Name] == "os" && (node.Sel.Name == "Stdout" || node.Sel.Name == "Stderr") {
					found = append(found, directOutput{function, "uses os." + node.Sel.Name})
				}
			case *ast.CallExpr:
				switch fun := node.Fun.(type) {
				case *ast.SelectorExpr:
					if pkg, ok := fun.X.(*ast.Ident); ok && local[pkg.Name] == "fmt" && strings.HasPrefix(fun.Sel.Name, "Print") {
						found = append(found, directOutput{function, "calls fmt." + fun.Sel.Name})
					}
				case *ast.Ident:
					if (fun.Name == "print" || fun.Name == "println") && !declared[fun.Name] {
						found = append(found, directOutput{function, "calls builtin " + fun.Name})
					}
				}
			}
			return true
		})
	}
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok {
			inspect(function.Name.Name, function)
		} else {
			inspect("", declaration)
		}
	}
	return found
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: Process output is safe only if every write goes through the typed diagnostics boundary.
// Risk: One direct log.Printf, fmt.Println, or os.Stderr write can print an error that carries a secret or personal value.
func TestProductionCodeWritesOnlyThroughDiagnostics(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	used := make([]bool, len(outputExceptions))
	err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(file, "go.mod")); err == nil && file != root {
				return filepath.SkipDir // another module, such as an experiment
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
		relative = filepath.ToSlash(relative)
		for _, violation := range findDirectOutput(parsed) {
			allowed := false
			for i, exception := range outputExceptions {
				if exception.file == relative && (exception.function == "" || exception.function == violation.function) {
					allowed, used[i] = true, true
				}
			}
			if !allowed {
				t.Errorf("%s: %s %s; use internal/diagnostics", relative, violation.function, violation.what)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, exception := range outputExceptions {
		if !used[i] {
			t.Errorf("exception for %s %s (%s) no longer matches any direct write; remove it", exception.file, exception.function, exception.why)
		}
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: The guard is worthless if an alias or a different stream slips past it.
// Risk: A guard that passes on code that logs directly gives false assurance that secrets cannot reach the output.
func TestOutputGuardDetectsDirectWritesAndAllowsOrdinaryUse(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		found int
	}{
		{"log import", `import "log"`, 1},
		{"aliased slog import", `import l "log/slog"`, 1},
		{"fmt.Println", `import "fmt"; func f() { fmt.Println("x") }`, 1},
		{"aliased fmt.Printf", `import f "fmt"; func g() { f.Printf("x") }`, 1},
		{"os.Stderr method", `import "os"; func f() { os.Stderr.WriteString("x") }`, 1},
		{"aliased os.Stdout passed to Fprintln", `import ("fmt"; o "os"); func f() { fmt.Fprintln(o.Stdout, "x") }`, 1},
		{"stream stored in a variable", `import "os"; var sink = os.Stderr`, 1},
		{"print builtin", `func f() { println("x") }`, 1},
		{"formatting and environment are allowed", `import ("fmt"; "os"); func f() string { return fmt.Sprintf("%s", os.Getenv("A")) }`, 0},
		{"a local function named println is not the builtin", `func println(string) {}; func f() { println("x") }`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "case.go", "package p\n"+tc.src, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(findDirectOutput(file)); got != tc.found {
				t.Fatalf("findDirectOutput reported %d, want %d", got, tc.found)
			}
		})
	}
}
