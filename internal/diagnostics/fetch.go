package diagnostics

import "time"

// Outcome is the closed result class of a fetch cycle or phase.
type Outcome uint8

const (
	OutcomeUnknown Outcome = iota
	OutcomeSuccess
	OutcomePartial
	OutcomeFailed
	OutcomeCancelled
)

var outcomeNames = [...]string{
	OutcomeUnknown: "unknown", OutcomeSuccess: "success", OutcomePartial: "partial",
	OutcomeFailed: "failed", OutcomeCancelled: "cancelled",
}

func (o Outcome) name() string { return name(outcomeNames[:], int(o)) }

// CursorKind names which cursor moved. The cursor value is never recorded.
type CursorKind uint8

const (
	CursorUnknown CursorKind = iota
	CursorScheduler
	CursorCatalog
	CursorCalendar
	CursorRecheck
)

var cursorKindNames = [...]string{
	CursorUnknown: "unknown", CursorScheduler: "scheduler", CursorCatalog: "catalog",
	CursorCalendar: "calendar", CursorRecheck: "recheck",
}

func (k CursorKind) name() string { return name(cursorKindNames[:], int(k)) }

// CursorAction says what an accepted cursor update did.
type CursorAction uint8

const (
	CursorActionUnknown CursorAction = iota
	CursorAdvanced
	CursorReset
	CursorUnchanged
)

var cursorActionNames = [...]string{
	CursorActionUnknown: "unknown", CursorAdvanced: "advanced", CursorReset: "reset", CursorUnchanged: "unchanged",
}

func (a CursorAction) name() string { return name(cursorActionNames[:], int(a)) }

// BudgetScope names the time budget that ran out or could not be granted.
type BudgetScope uint8

const (
	BudgetUnknown BudgetScope = iota
	BudgetCycle
	BudgetSource
	BudgetCatalog
	BudgetCalendar
	BudgetCandidate
)

var budgetScopeNames = [...]string{
	BudgetUnknown: "unknown", BudgetCycle: "cycle", BudgetSource: "source", BudgetCatalog: "catalog",
	BudgetCalendar: "calendar", BudgetCandidate: "candidate",
}

func (s BudgetScope) name() string { return name(budgetScopeNames[:], int(s)) }

// FetchTotals are what one cycle actually did. They are not the current state
// of the database: a source or occurrence can be counted in more than one
// cycle, and received and saved counts include rechecks of the same
// occurrence.
type FetchTotals struct {
	// Sources are distinct sources the cycle began to fetch.
	Sources int
	// Calendars are distinct calendars whose events fetch began.
	Calendars int
	// Pages are Calendar API list responses received.
	Pages int
	// Received are occurrences normalized from a Calendar API response.
	Received int
	// Saved is the number of SaveOccurrence calls that succeeded.
	Saved int
	// Cancelled and Unknown are saved occurrences that were an explicit
	// provider cancellation and a lookup that could not be completed. An
	// inferred cancellation is not counted.
	Cancelled, Unknown int
	// Partial and Failed are phases whose final status was stored as such.
	Partial, Failed int
}

// CycleResult is the single final record of a fetch cycle.
type CycleResult struct {
	Outcome Outcome
	Reason  Reason
	Elapsed time.Duration
	Totals  FetchTotals
}

// PhaseResult is the stored result of one fetch phase. Zero slots and
// generation are not observed and are left out.
type PhaseResult struct {
	Phase   Phase
	Outcome Outcome
	// Reason says why a partial or failed phase was not complete.
	Reason Reason
	// SourceSlot and CalendarSlot number the sources and calendars of one
	// cycle from 1. They are not stored and do not identify anything.
	SourceSlot, CalendarSlot int
	Generation               int64
	Pages                    int
	Received, Saved          int
	Cancelled, Unknown       int
	// UpstreamStatus is the status of a Calendar API response that was
	// received; 0 when there was none.
	UpstreamStatus int
}

// BudgetExhausted reports a time budget that was spent (Reason
// ReasonDeadlineExceeded) or that was too small to start new work (Reason
// ReasonBudgetInsufficient).
type BudgetExhausted struct {
	Scope     BudgetScope
	Reason    Reason
	Budget    time.Duration
	Remaining time.Duration
}
