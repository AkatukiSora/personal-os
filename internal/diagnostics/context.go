package diagnostics

import (
	"context"

	"github.com/google/uuid"
)

// CycleID identifies one fetch cycle in the log. It is generated here, is not
// stored, and is never read from input.
type CycleID struct{ value string }

// NewCycleID returns a fresh ID. If the system cannot supply random bytes it
// returns the zero value, which leaves cycle_id out of every line; a log
// correlation ID is never a reason to stop a fetch cycle.
func NewCycleID() CycleID {
	id, err := uuid.NewRandom()
	if err != nil {
		return CycleID{}
	}
	return CycleID{value: id.String()}
}

type (
	cycleKey     struct{}
	requestKey   struct{}
	operationKey struct{}
)

// WithCycle carries the cycle ID to everything the cycle calls, so a database
// or token refresh event can be tied to the cycle that caused it.
func WithCycle(ctx context.Context, id CycleID) context.Context {
	return context.WithValue(ctx, cycleKey{}, id)
}

// WithRequest carries the request ID to the synchronous work of one HTTP
// request. Only the request ID is kept, not the method or route.
func WithRequest(ctx context.Context, req Request) context.Context {
	return context.WithValue(ctx, requestKey{}, req.id)
}

// WithOperation names the repository step that runs under ctx. Database
// events report this value instead of any SQL; an inner step replaces it.
func WithOperation(ctx context.Context, operation Operation) context.Context {
	return context.WithValue(ctx, operationKey{}, operation)
}

func operationFrom(ctx context.Context, fallback Operation) Operation {
	if operation, ok := ctx.Value(operationKey{}).(Operation); ok {
		return operation
	}
	return fallback
}
