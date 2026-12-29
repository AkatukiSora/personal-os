package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// Contract: A delivery is retried only when its prior failure proves no request was accepted.
// Why: A timeout or stale attempt may hide an accepted webhook request.
// Risk: Treating an unknown result as retryable can send duplicate reminders.
func TestDeliveryRetryIsFiniteAndUnknownIsTerminal(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	delivery := Delivery{
		ID: uuid.New(), NotificationID: uuid.New(), Sequence: 0, PlanRevision: 1,
		DueAt: now, ExpiresAt: now.Add(3 * time.Minute), State: DeliveryPending,
	}
	for attempt, wait := range []time.Duration{30 * time.Second, time.Minute} {
		token := uuid.New()
		claimed, err := delivery.Claim(token, now)
		if err != nil || claimed.AttemptCount != int32(attempt+1) {
			t.Fatalf("claim attempt %d: %v", attempt+1, err)
		}
		delivery, err = claimed.Finish(token, Result{Kind: ResultKindDefinitelyNotSentRetryable}, now)
		if err != nil || delivery.State != DeliveryRetryWait || delivery.NextAttemptAt == nil || !delivery.NextAttemptAt.Equal(now.Add(wait)) {
			t.Fatalf("retry attempt %d did not use the finite delay: %v", attempt+1, err)
		}
		now = *delivery.NextAttemptAt
	}
	third, err := delivery.Claim(uuid.New(), now)
	if err != nil || third.AttemptCount != 3 {
		t.Fatalf("claim final attempt: %v", err)
	}
	delivery, err = third.Finish(*third.AttemptToken, Result{Kind: ResultKindDefinitelyNotSentRetryable}, now)
	if err != nil || delivery.State != DeliveryFailed || delivery.LastResult == nil || *delivery.LastResult != ResultExhausted {
		t.Fatalf("third known failure was not exhausted: %v", err)
	}

	unknown, err := NewDelivery(uuid.New(), uuid.New(), 0, 1, now, now.Add(3*time.Minute), now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := unknown.Claim(uuid.New(), now)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err = claimed.Finish(*claimed.AttemptToken, Result{Kind: ResultKindUnknown}, now)
	if err != nil || unknown.State != DeliveryUnknown {
		t.Fatalf("unknown result was not isolated: %v", err)
	}
	if _, err := unknown.Claim(uuid.New(), now.Add(time.Minute)); err == nil {
		t.Fatal("unknown delivery became claimable")
	}
}

// Contract: A delivery cannot start at or after its exclusive expiration boundary.
// Why: An overdue reminder must not be emitted after its usefulness window.
// Risk: A race at expiry can produce a late notification.
func TestDeliveryExpiresAtExclusiveBoundary(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	delivery, err := NewDelivery(uuid.New(), uuid.New(), 0, 1, now, now.Add(time.Minute), now)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := delivery.Expire(now.Add(time.Minute))
	if err != nil || expired.State != DeliveryExpired {
		t.Fatalf("deadline boundary did not expire delivery: %v", err)
	}
}
