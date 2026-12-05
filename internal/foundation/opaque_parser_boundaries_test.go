package foundation_test

import (
	"errors"
	"strings"
	"testing"

	executiondomain "github.com/AkatukiSora/personal-os/internal/execution/domain"
	"github.com/AkatukiSora/personal-os/internal/foundation"
	observationdomain "github.com/AkatukiSora/personal-os/internal/observation/domain"
	schedulingdomain "github.com/AkatukiSora/personal-os/internal/scheduling/domain"
)

// Why: Every opaque identifier parser must preserve the same exact ASCII boundary without normalization.
// Risk: Context-specific identifiers could accept malformed or normalized references that base IDs reject.
// Contract: ARCH-001 / core.id / opaque-ID through opaque-ReevaluationID
func TestContextOpaqueParsersMatchIDBoundary(t *testing.T) {
	parsers := []struct {
		name string
		call func(string) (string, bool, error)
	}{
		{name: "ID", call: func(raw string) (string, bool, error) {
			value, err := foundation.ParseID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "PersonID", call: func(raw string) (string, bool, error) {
			value, err := foundation.ParsePersonID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "AgentID", call: func(raw string) (string, bool, error) {
			value, err := foundation.ParseAgentID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "PolicyID", call: func(raw string) (string, bool, error) {
			value, err := observationdomain.ParsePolicyID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "CollectionKind", call: func(raw string) (string, bool, error) {
			value, err := observationdomain.ParseCollectionKind(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "ExecutionID", call: func(raw string) (string, bool, error) {
			value, err := executiondomain.ParseExecutionID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "ReevaluationID", call: func(raw string) (string, bool, error) {
			value, err := schedulingdomain.ParseReevaluationID(raw)
			return value.String(), value.IsZero(), err
		}},
	}
	valid := []string{"A", "agent-synthetic-1", "a:b.C_2-3", strings.Repeat("a", 128)}
	invalid := []string{"", " a", "a ", "日本語", "a/b", strings.Repeat("a", 129)}
	for _, parser := range parsers {
		t.Run(parser.name, func(t *testing.T) {
			for _, raw := range valid {
				got, zero, err := parser.call(raw)
				if err != nil || zero || got != raw {
					t.Errorf("Parse(%q)=(%q, zero=%t, %v), want exact valid value", raw, got, zero, err)
				}
			}
			for _, raw := range invalid {
				got, zero, err := parser.call(raw)
				if !errors.Is(err, foundation.ErrInvalid) || !zero || got != "" {
					t.Errorf("Parse(%q)=(%q, zero=%t, %v), want zero and ErrInvalid", raw, got, zero, err)
				}
			}
		})
	}
}
