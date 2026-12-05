package foundation

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/AkatukiSora/personal-os"

type opaqueProbe struct {
	name      string
	pkg       string
	typeName  string
	fieldName string
	parser    string
}

// Why: Opaque IDs must reject every ordinary external construction path while allowing Parse.
// Risk: A consumer could bypass validation and pass a forged identifier into domain state.
// Contract: core.id.opaque / RDC-001 / opaque-ID through opaque-ReevaluationID
func TestOpaqueIDsRejectExternalConstruction(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	probes := []opaqueProbe{
		{name: "ID", pkg: "internal/foundation", typeName: "ID", fieldName: "id", parser: "ParseID"},
		{name: "PersonID", pkg: "internal/foundation", typeName: "PersonID", fieldName: "personID", parser: "ParsePersonID"},
		{name: "AgentID", pkg: "internal/foundation", typeName: "AgentID", fieldName: "agentID", parser: "ParseAgentID"},
		{name: "PolicyID", pkg: "internal/observation/domain", typeName: "PolicyID", fieldName: "policyID", parser: "ParsePolicyID"},
		{name: "CollectionKind", pkg: "internal/observation/domain", typeName: "CollectionKind", fieldName: "collectionKind", parser: "ParseCollectionKind"},
		{name: "ExecutionID", pkg: "internal/execution/domain", typeName: "ExecutionID", fieldName: "executionID", parser: "ParseExecutionID"},
		{name: "ReevaluationID", pkg: "internal/scheduling/domain", typeName: "ReevaluationID", fieldName: "reevaluationID", parser: "ParseReevaluationID"},
	}

	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			importPath := modulePath + "/" + probe.pkg
			pkg, err := loadOpaquePackage(repoRoot, importPath, probe)
			if err != nil {
				t.Fatal(err)
			}
			loader := singlePackageImporter{path: importPath, pkg: pkg}
			for _, construction := range []struct {
				name string
				expr string
			}{
				{name: "raw cast", expr: "p." + probe.typeName + `(raw)`},
				{name: "keyed literal", expr: "p." + probe.typeName + "{" + probe.fieldName + ": raw}"},
				{name: "positional literal", expr: "p." + probe.typeName + "{raw}"},
			} {
				t.Run(construction.name, func(t *testing.T) {
					source := "package probe\nimport p \"" + importPath + "\"\nvar raw = \"a/b\"\nvar forged p." + probe.typeName + " = " + construction.expr + "\n"
					if err := typeCheck(source, loader); err == nil {
						t.Errorf("%s unexpectedly type-checked", construction.expr)
					}
				})
			}

			source := "package probe\nimport p \"" + importPath + "\"\nvar parsed, parseErr = p." + probe.parser + `( "synthetic-1" )` + "\n"
			if err := typeCheck(source, loader); err != nil {
				t.Errorf("Parse control did not type-check: %v", err)
			}
		})
	}
}

func loadOpaquePackage(root, importPath string, probe opaqueProbe) (*types.Package, error) {
	dir := filepath.Join(root, strings.TrimPrefix(importPath, modulePath+"/"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var packageName string
	var typeSpec *ast.TypeSpec
	var parseFunction *ast.FuncDecl
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.AllErrors)
		if err != nil {
			return nil, err
		}
		packageName = file.Name.Name
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.GenDecl:
				if declaration.Tok != token.TYPE {
					continue
				}
				for _, spec := range declaration.Specs {
					candidate := spec.(*ast.TypeSpec)
					if candidate.Name.Name == probe.typeName {
						typeSpec = candidate
					}
				}
			case *ast.FuncDecl:
				if declaration.Recv == nil && declaration.Name.Name == probe.parser {
					parseFunction = declaration
				}
			}
		}
	}
	if typeSpec == nil || parseFunction == nil {
		return nil, os.ErrNotExist
	}
	structure, ok := typeSpec.Type.(*ast.StructType)
	if !ok || len(structure.Fields.List) != 1 || len(structure.Fields.List[0].Names) != 1 || structure.Fields.List[0].Names[0].Name != probe.fieldName {
		return nil, errors.New("opaque ID must have exactly its named private field")
	}
	fieldType, ok := structure.Fields.List[0].Type.(*ast.Ident)
	if !ok || fieldType.Name != "string" || structure.Fields.List[0].Names[0].IsExported() {
		return nil, errors.New("opaque ID field must be a private string")
	}

	file := &ast.File{Name: ast.NewIdent(packageName), Decls: []ast.Decl{
		&ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{typeSpec}},
		&ast.FuncDecl{Name: parseFunction.Name, Type: parseFunction.Type},
	}}
	pkg, err := (&types.Config{}).Check(importPath, fset, []*ast.File{file}, nil)
	return pkg, err
}

func typeCheck(source string, importer types.Importer) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "probe.go", source, parser.AllErrors)
	if err != nil {
		return err
	}
	_, err = (&types.Config{Importer: importer}).Check("probe", fset, []*ast.File{file}, nil)
	return err
}

type singlePackageImporter struct {
	path string
	pkg  *types.Package
}

func (i singlePackageImporter) Import(importPath string) (*types.Package, error) {
	if importPath != i.path {
		return nil, errors.New("unexpected import: " + importPath)
	}
	return i.pkg, nil
}
