package archtest

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Context 間の共有を許す internal 配下のパッケージ。PersonID/AgentID などの参照 ID は
// foundation に置かれ、他 Context の Aggregate を import せずに ID を共有できる。
// version は Bounded Context ではなく、domain からの import は ARCH-001 側で禁止する。
var sharedInternal = map[string]bool{"foundation": true, "version": true}

// domain が持ち込んではならない標準ライブラリ。永続化・通信・OS は Infrastructure の関心事。
var domainForbiddenStd = []string{"database/sql", "net/http", "os", "plugin", "syscall", "unsafe"}

// boundaryViolations は placement（module root からの相対パス）に置かれた Go ソースの import を検査する。
// ARCH-001: domain は標準ライブラリ（上記を除く）、foundation、自 Context の domain だけを import できる。
// ARCH-002: 他 Context（foundation/version を除く）のパッケージは、Aggregate・Repository を含め import できない。
func boundaryViolations(modulePath, placement, src string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), placement, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(filepath.ToSlash(placement), "/")
	if len(parts) < 3 || parts[0] != "internal" {
		return nil, nil
	}
	isTest := strings.HasSuffix(placement, "_test.go")
	// shortcut: foundation の外部テストは全 Context の parser が同じ ID 境界を持つことを横断検証するため免除する。
	// 本番コードの foundation は対象のまま。foundation が Context に依存するテストを増やすなら ADR で見直す。
	if parts[1] == "foundation" && isTest {
		return nil, nil
	}
	own, isDomain := parts[1], len(parts) > 3 && parts[2] == "domain" && !isTest
	internalRoot := modulePath + "/internal/"

	var violations []string
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		if target, ok := strings.CutPrefix(importPath, internalRoot); ok {
			context, _, _ := strings.Cut(target, "/")
			if context != own && !sharedInternal[context] {
				violations = append(violations, fmt.Sprintf("ARCH-002 %s imports another context: %s", placement, importPath))
			}
		}
		if isDomain && !domainMayImport(modulePath, own, importPath) {
			violations = append(violations, fmt.Sprintf("ARCH-001 %s: domain must not import %s", placement, importPath))
		}
	}
	return violations, nil
}

func domainMayImport(modulePath, own, importPath string) bool {
	if first, _, _ := strings.Cut(importPath, "/"); !strings.Contains(first, ".") {
		for _, forbidden := range domainForbiddenStd {
			if importPath == forbidden || strings.HasPrefix(importPath, forbidden+"/") {
				return false
			}
		}
		return true
	}
	internalRoot := modulePath + "/internal/"
	return importPath == internalRoot+"foundation" || importPath == internalRoot+own+"/domain" ||
		strings.HasPrefix(importPath, internalRoot+own+"/domain/")
}

// Contract: ARCH-001 / ARCH-002 / boundary-violations-detected
// Why: A violation must be reported whichever rule it breaks, and a legal ID reference must not be blocked.
// Risk: A checker that misses one violation kind lets context coupling grow unnoticed; one that over-reports blocks legitimate ID sharing.
func TestBoundaryRules(t *testing.T) {
	const module = "example.test/m"
	cases := []struct {
		name      string
		placement string
		src       string
		want      string // 期待する違反の接頭辞。空なら違反なし。
	}{
		{
			name:      "other context aggregate",
			placement: "internal/scheduling/application/x.go",
			src:       "package application\nimport \"example.test/m/internal/observation/domain\"\nvar _ = domain.NewPolicy",
			want:      "ARCH-002",
		},
		{
			name:      "other context repository",
			placement: "internal/scheduling/application/x.go",
			src:       "package application\nimport id \"example.test/m/internal/observation/domain\"\nvar _ id.Repository",
			want:      "ARCH-002",
		},
		{
			name:      "domain imports infrastructure package",
			placement: "internal/observation/domain/x.go",
			src:       "package domain\nimport \"database/sql\"\nvar _ sql.DB",
			want:      "ARCH-001",
		},
		{
			name:      "domain imports third party",
			placement: "internal/observation/domain/x.go",
			src:       "package domain\nimport _ \"github.com/jackc/pgx/v5\"",
			want:      "ARCH-001",
		},
		{
			name:      "ID reference through foundation",
			placement: "internal/scheduling/domain/x.go",
			src:       "package domain\nimport \"example.test/m/internal/foundation\"\nvar _ foundation.AgentID",
		},
		{
			name:      "own domain subpackage and pure stdlib",
			placement: "internal/observation/domain/x.go",
			src:       "package domain\nimport (\n\"time\"\n\"example.test/m/internal/observation/domain/value\"\n)\nvar _ time.Time\nvar _ value.V",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := boundaryViolations(module, c.placement, c.src)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" && len(got) != 0 {
				t.Fatalf("unexpected violations: %v", got)
			}
			if c.want != "" && (len(got) == 0 || !strings.HasPrefix(got[0], c.want)) {
				t.Fatalf("want %s violation, got %v", c.want, got)
			}
		})
	}
}

// Contract: ARCH-001 / ARCH-002 / repository-respects-boundaries
// Why: Context boundaries must hold in the real code, not only in fragments.
// Risk: Without scanning the repository, a violating import merges silently and ARCH-001/002 stay unenforced.
func TestRepositoryRespectsBoundaries(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	modulePath := ""
	for _, line := range strings.Split(string(mod), "\n") {
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			modulePath = strings.TrimSpace(rest)
		}
	}
	if modulePath == "" {
		t.Fatal("go.mod has no module line")
	}

	err = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || filepath.Ext(p) != ".go" {
			return walkErr
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		violations, err := boundaryViolations(modulePath, rel, string(src))
		for _, v := range violations {
			t.Error(v)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
