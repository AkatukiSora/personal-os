package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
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

// outputScope is where direct writes are counted: one function, or the imports
// and package-level code of a file when function is empty.
type outputScope struct {
	file     string
	function string
}

type outputException struct {
	count int // exactly this many direct writes may exist in the scope
	why   string
}

// outputExceptions lists the only production code allowed to write directly.
// The count must match exactly: a new write inside an excepted scope fails, and
// so does a removed write that leaves a stale permission behind.
var outputExceptions = map[outputScope]outputException{
	{"internal/diagnostics/logger.go", ""}:               {1, "imports log/slog, the sink that every other package must use"},
	{"internal/diagnostics/logger.go", "NewStdout"}:      {1, "opens the sink's only process stream"},
	{"internal/diagnostics/stdlog.go", ""}:               {1, "imports log to give net/http a logger whose bytes are discarded"},
	{"internal/diagnostics/stdlog.go", "ServerErrorLog"}: {1, "creates that logger; its sink never reads what it is given"},
	// serve and everything it calls are deliberately not covered here.
	{"cmd/personal-os/main.go", "main"}: {2, "the -version output and the migrations export usage and error text"},
	// The two entries below go away with the fetcher diagnostics change.
	{"internal/source/application/fetcher.go", ""}:    {1, "legacy log import"},
	{"internal/source/application/fetcher.go", "run"}: {5, "legacy log.Print calls"},
}

// outputMismatches compares the direct writes found in each scope with the
// exceptions and returns one message per scope that differs.
func outputMismatches(found map[outputScope][]string, exceptions map[outputScope]outputException) []string {
	var problems []string
	for scope, writes := range found {
		if len(writes) > exceptions[scope].count {
			problems = append(problems, fmt.Sprintf("%s %q: %d direct writes (%s), %d allowed; use internal/diagnostics",
				scope.file, scope.function, len(writes), strings.Join(writes, ", "), exceptions[scope].count))
		}
	}
	for scope, exception := range exceptions {
		if len(found[scope]) < exception.count {
			problems = append(problems, fmt.Sprintf("%s %q: %d direct writes remain but %d are allowed (%s); lower or remove the exception",
				scope.file, scope.function, len(found[scope]), exception.count, exception.why))
		}
	}
	slices.Sort(problems)
	return problems
}

// findDirectOutput reports imports of log and log/slog, calls on the log
// package, uses of os.Stdout and os.Stderr under any import name (which covers
// fmt.Fprint* and Write on them), fmt.Print*, and the print/println builtins.
// It guards against accidental bypasses; it is not a verifier for adversarial
// code.
func findDirectOutput(file *ast.File) []directOutput {
	var found []directOutput
	local := map[string]string{} // import name -> path, for log, os and fmt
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
			local[name] = importPath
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
					if pkg, ok := fun.X.(*ast.Ident); ok {
						switch {
						case local[pkg.Name] == "fmt" && strings.HasPrefix(fun.Sel.Name, "Print"):
							found = append(found, directOutput{function, "calls fmt." + fun.Sel.Name})
						case local[pkg.Name] == "log":
							found = append(found, directOutput{function, "calls log." + fun.Sel.Name})
						}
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
	found := map[outputScope][]string{}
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
			scope := outputScope{relative, violation.function}
			found[scope] = append(found[scope], violation.what)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range outputMismatches(found, outputExceptions) {
		t.Error(problem)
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
		{"aliased log call", `import l "log"; func f() { l.Print("x") }`, 2},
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

// Contract: docs/security.md / no-secret-in-logs.
// Why: An exception is only safe if it covers exactly the writes that were reviewed.
// Risk: A permission that is wider than its reviewed writes lets a new direct write into an excepted function, and one that outlives its writes hides that the cleanup was missed.
func TestOutputExceptionsMustMatchExactly(t *testing.T) {
	exceptions := map[outputScope]outputException{
		{"a.go", ""}:    {1, "import"},
		{"a.go", "run"}: {5, "calls"},
	}
	writes := func(count int) []string { return make([]string, count) }
	cases := []struct {
		name     string
		found    map[outputScope][]string
		problems int
	}{
		{"exactly as allowed", map[outputScope][]string{{"a.go", ""}: writes(1), {"a.go", "run"}: writes(5)}, 0},
		{"one more write in an excepted function", map[outputScope][]string{{"a.go", ""}: writes(1), {"a.go", "run"}: writes(6)}, 1},
		{"a write in another function of an excepted file", map[outputScope][]string{{"a.go", ""}: writes(1), {"a.go", "run"}: writes(5), {"a.go", "other"}: writes(1)}, 1},
		{"a write in a file without exceptions", map[outputScope][]string{{"a.go", ""}: writes(1), {"a.go", "run"}: writes(5), {"b.go", "run"}: writes(1)}, 1},
		{"a removed write leaves a stale permission", map[outputScope][]string{{"a.go", ""}: writes(1), {"a.go", "run"}: writes(4)}, 1},
		{"every write removed", map[outputScope][]string{}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := outputMismatches(tc.found, exceptions); len(got) != tc.problems {
				t.Fatalf("outputMismatches reported %d problems %q, want %d", len(got), got, tc.problems)
			}
		})
	}
}
