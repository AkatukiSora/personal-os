package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Why: Every repository test must document the failure it prevents.
// Risk: Tests without intent can pass without protecting a meaningful contract.
func TestRepositoryTestIntent(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	err = filepath.WalkDir(repoRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
		if err != nil {
			t.Errorf("%s: parse test file: %v", path, err)
			return nil
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if ok && !testIntentIsValid(function) {
				t.Errorf("%s: %s must have a preceding comment containing Why: and Risk:", path, function.Name.Name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Why: The policy must distinguish required rationale from unrelated comments.
// Risk: A permissive check would let unmotivated tests bypass ARCH-010.
func TestTestIntentBoundaries(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		valid bool
	}{
		{name: "missing comment", src: "func TestExample() {}", valid: false},
		{name: "Why only", src: "// Why: protects behavior.\nfunc TestExample() {}", valid: false},
		{name: "Why and Risk", src: "// Why: protects behavior.\n// Risk: regression harms users.\nfunc TestExample() {}", valid: true},
		{name: "not a Test function", src: "func Example() {}", valid: true},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "case_test.go", "package example\n"+testCase.src, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			function := file.Decls[0].(*ast.FuncDecl)
			if got := testIntentIsValid(function); got != testCase.valid {
				t.Errorf("testIntentIsValid(%s) = %t, want %t", function.Name.Name, got, testCase.valid)
			}
		})
	}
}

func testIntentIsValid(function *ast.FuncDecl) bool {
	if !strings.HasPrefix(function.Name.Name, "Test") {
		return true
	}
	if function.Doc == nil {
		return false
	}
	comment := function.Doc.Text()
	return strings.Contains(comment, "Why:") && strings.Contains(comment, "Risk:")
}
