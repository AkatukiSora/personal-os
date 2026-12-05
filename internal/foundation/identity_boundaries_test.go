package foundation

import (
	"errors"
	"strings"
	"testing"
)

// Why: Person and agent identifiers must use the same opaque validation as aggregate IDs.
// Risk: Invalid ownership references can bypass the domain's identity and authorization boundaries.
// Contract: core.id.opaque / opaque-ID / opaque-PersonID / opaque-AgentID
func TestIdentityOpaqueParsersRejectInvalidReferences(t *testing.T) {
	for _, parser := range []struct {
		name string
		call func(string) (string, bool, error)
	}{
		{name: "ID", call: func(raw string) (string, bool, error) {
			value, err := ParseID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "PersonID", call: func(raw string) (string, bool, error) {
			value, err := ParsePersonID(raw)
			return value.String(), value.IsZero(), err
		}},
		{name: "AgentID", call: func(raw string) (string, bool, error) {
			value, err := ParseAgentID(raw)
			return value.String(), value.IsZero(), err
		}},
	} {
		t.Run(parser.name, func(t *testing.T) {
			valid := strings.Repeat("a", 128)
			if got, zero, err := parser.call(valid); err != nil || zero || got != valid {
				t.Fatalf("parse valid boundary = (%q, zero=%t, %v), want exact 128-byte ID", got, zero, err)
			}
			for _, raw := range []string{"", " a", "a ", "日本語", "a/b", strings.Repeat("a", 129)} {
				if got, zero, err := parser.call(raw); !errors.Is(err, ErrInvalid) || !zero || got != "" {
					t.Errorf("parse(%q) = (%q, zero=%t, %v), want empty zero and ErrInvalid", raw, got, zero, err)
				}
			}
		})
	}
}

// Why: Principals must not exist without a recognized kind, subject, and person owner.
// Risk: Incomplete identity context can make later service authorization ambiguous.
// Contract: core.principal / zero_boundaries
func TestPrincipalRejectsZeroAndUnknownReferences(t *testing.T) {
	subject, _ := ParseID("subject-synthetic-1")
	person, _ := ParsePersonID("person-synthetic-1")
	for _, testCase := range []struct {
		name    string
		kind    PrincipalKind
		subject ID
		person  PersonID
	}{
		{name: "zero kind", kind: 0, subject: subject, person: person},
		{name: "unknown kind", kind: Provider + 1, subject: subject, person: person},
		{name: "zero subject", kind: Human, subject: ID{}, person: person},
		{name: "zero person", kind: Human, subject: subject, person: PersonID{}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := NewPrincipal(testCase.kind, testCase.subject, testCase.person)
			if !errors.Is(err, ErrInvalid) || got.Kind() != 0 || !got.Subject().IsZero() || !got.Person().IsZero() {
				t.Fatalf("NewPrincipal()=(%+v, %v), want zero principal and ErrInvalid", got, err)
			}
		})
	}
}
