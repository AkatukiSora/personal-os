package foundation

import (
	"errors"
	"time"
)

var (
	ErrInvalid     = errors.New("invalid")
	ErrNotFound    = errors.New("not found")
	ErrConflict    = errors.New("conflict")
	ErrExpired     = errors.New("expired")
	ErrStopped     = errors.New("stopped")
	ErrTransition  = errors.New("invalid transition")
	ErrForbidden   = errors.New("forbidden")
	ErrUnavailable = errors.New("unavailable")
	ErrCorrupt     = errors.New("corrupt persisted state")
)

type ID struct{ id string }
type PersonID struct{ personID string }
type AgentID struct{ agentID string }

func ParseID(raw string) (ID, error) {
	if !validID(raw) {
		return ID{}, ErrInvalid
	}
	return ID{id: raw}, nil
}

func ParsePersonID(raw string) (PersonID, error) {
	if !validID(raw) {
		return PersonID{}, ErrInvalid
	}
	return PersonID{personID: raw}, nil
}

func ParseAgentID(raw string) (AgentID, error) {
	if !validID(raw) {
		return AgentID{}, ErrInvalid
	}
	return AgentID{agentID: raw}, nil
}

func validID(raw string) bool {
	if len(raw) == 0 || len(raw) > 128 || !isASCIIAlphaNumeric(raw[0]) {
		return false
	}
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		if !isASCIIAlphaNumeric(c) && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlphaNumeric(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func (v ID) String() string       { return v.id }
func (v ID) IsZero() bool         { return v.id == "" }
func (v PersonID) String() string { return v.personID }
func (v PersonID) IsZero() bool   { return v.personID == "" }
func (v AgentID) String() string  { return v.agentID }
func (v AgentID) IsZero() bool    { return v.agentID == "" }

type PrincipalKind uint8

const (
	Human PrincipalKind = iota + 1
	Agent
	Workload
	Provider
)

type Principal struct {
	kind    PrincipalKind
	subject ID
	person  PersonID
}

func NewPrincipal(kind PrincipalKind, subject ID, person PersonID) (Principal, error) {
	if kind < Human || kind > Provider || subject.IsZero() || person.IsZero() {
		return Principal{}, ErrInvalid
	}
	return Principal{kind: kind, subject: subject, person: person}, nil
}

func (p Principal) Kind() PrincipalKind { return p.kind }
func (p Principal) Subject() ID         { return p.subject }
func (p Principal) Person() PersonID    { return p.person }

type Deadline struct{ at time.Time }

func NewDeadline(at time.Time) (Deadline, error) {
	if at.IsZero() {
		return Deadline{}, ErrInvalid
	}
	return Deadline{at: at.UTC()}, nil
}

func (d Deadline) At() time.Time { return d.at }

func (d Deadline) Allows(now time.Time) bool {
	return !d.at.IsZero() && !now.IsZero() && now.Before(d.at)
}
