package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInvalid   = errors.New("invalid notification data")
	ErrConflict  = errors.New("notification state conflict")
	ErrNotFound  = errors.New("notification not found")
	ErrCorrupt   = errors.New("corrupt notification data")
	ErrNotDue    = errors.New("notification is not due")
	ErrTerminal  = errors.New("notification delivery is terminal")
	ErrExhausted = errors.New("notification delivery attempts exhausted")
	ErrExpired   = errors.New("notification delivery deadline passed")
)

type DeliveryState string

const (
	DeliveryPending   DeliveryState = "pending"
	DeliverySending   DeliveryState = "sending"
	DeliveryRetryWait DeliveryState = "retry_wait"
	DeliveryDelivered DeliveryState = "delivered"
	DeliveryUnknown   DeliveryState = "unknown"
	DeliveryFailed    DeliveryState = "failed"
	DeliveryExpired   DeliveryState = "expired"
	DeliveryCancelled DeliveryState = "cancelled"
)

type LastResult string

const (
	ResultAccepted              LastResult = "accepted"
	ResultPreSendFailure        LastResult = "pre_send_failure"
	ResultRateLimited           LastResult = "rate_limited"
	ResultRejected              LastResult = "rejected"
	ResultAmbiguous             LastResult = "ambiguous"
	ResultExhausted             LastResult = "exhausted"
	ResultDeadline              LastResult = "deadline"
	ResultSourceCancelled       LastResult = "source_cancelled"
	ResultStageRemoved          LastResult = "stage_removed"
	ResultUserResponse          LastResult = "user_response"
	ResultRestoreReconciliation LastResult = "restore_reconciliation"
)

type ResultKind uint8

const (
	ResultKindAccepted ResultKind = iota + 1
	ResultKindDefinitelyNotSentRetryable
	ResultKindRateLimited
	ResultKindRejected
	ResultKindUnknown
)

type Result struct {
	Kind              ResultKind
	UpstreamStatus    *int32
	RetryAfterSeconds *int32
}

type Delivery struct {
	ID             uuid.UUID
	NotificationID uuid.UUID
	Sequence       int32
	PlanRevision   int64
	DueAt          time.Time
	ExpiresAt      time.Time
	State          DeliveryState
	AttemptCount   int32
	NextAttemptAt  *time.Time
	AttemptToken   *uuid.UUID
	StartedAt      *time.Time
	FinishedAt     *time.Time
	LastResult     *LastResult
	UpstreamStatus *int32
	UpdatedAt      time.Time
}

func NewDelivery(id, notificationID uuid.UUID, sequence int32, planRevision int64, dueAt, expiresAt, now time.Time) (Delivery, error) {
	if id == uuid.Nil || notificationID == uuid.Nil || sequence < 0 || planRevision < 1 || !validTime(dueAt) || !validTime(expiresAt) || !validTime(now) || !dueAt.Before(expiresAt) {
		return Delivery{}, ErrInvalid
	}
	return Delivery{
		ID: id, NotificationID: notificationID, Sequence: sequence, PlanRevision: planRevision,
		DueAt: dueAt.UTC(), ExpiresAt: expiresAt.UTC(), State: DeliveryPending,
		UpdatedAt: now.UTC(),
	}, nil
}

func RestoreDelivery(delivery Delivery) (Delivery, error) {
	if delivery.ID == uuid.Nil || delivery.NotificationID == uuid.Nil || delivery.Sequence < 0 || delivery.PlanRevision < 1 ||
		!validTime(delivery.DueAt) || !validTime(delivery.ExpiresAt) || !delivery.DueAt.Before(delivery.ExpiresAt) ||
		delivery.AttemptCount < 0 || delivery.AttemptCount > 3 || !validTime(delivery.UpdatedAt) || !validDeliveryState(delivery.State) {
		return Delivery{}, ErrInvalid
	}
	if delivery.NextAttemptAt != nil && !validTime(*delivery.NextAttemptAt) || delivery.StartedAt != nil && !validTime(*delivery.StartedAt) ||
		delivery.FinishedAt != nil && !validTime(*delivery.FinishedAt) || delivery.UpstreamStatus != nil && (*delivery.UpstreamStatus < 100 || *delivery.UpstreamStatus > 599) ||
		delivery.LastResult != nil && !validLastResult(*delivery.LastResult) {
		return Delivery{}, ErrInvalid
	}
	switch delivery.State {
	case DeliveryPending:
		if delivery.AttemptToken != nil || delivery.StartedAt != nil || delivery.FinishedAt != nil || delivery.NextAttemptAt != nil {
			return Delivery{}, ErrInvalid
		}
	case DeliveryRetryWait:
		if delivery.AttemptCount < 1 || delivery.AttemptCount > 2 || delivery.AttemptToken != nil || delivery.StartedAt != nil || delivery.FinishedAt != nil || delivery.NextAttemptAt == nil {
			return Delivery{}, ErrInvalid
		}
	case DeliverySending:
		if delivery.AttemptCount < 1 || delivery.AttemptToken == nil || *delivery.AttemptToken == uuid.Nil || delivery.StartedAt == nil || delivery.FinishedAt != nil || delivery.NextAttemptAt != nil {
			return Delivery{}, ErrInvalid
		}
	case DeliveryDelivered, DeliveryUnknown, DeliveryFailed, DeliveryExpired, DeliveryCancelled:
		if delivery.AttemptToken != nil || delivery.FinishedAt == nil || delivery.NextAttemptAt != nil {
			return Delivery{}, ErrInvalid
		}
	}
	delivery.DueAt, delivery.ExpiresAt, delivery.UpdatedAt = delivery.DueAt.UTC(), delivery.ExpiresAt.UTC(), delivery.UpdatedAt.UTC()
	return delivery, nil
}

func (d Delivery) Claim(token uuid.UUID, now time.Time) (Delivery, error) {
	if token == uuid.Nil || !validTime(now) {
		return Delivery{}, ErrInvalid
	}
	if d.State != DeliveryPending && d.State != DeliveryRetryWait {
		return Delivery{}, ErrTerminal
	}
	if now.Before(d.DueAt) || d.NextAttemptAt != nil && now.Before(*d.NextAttemptAt) {
		return Delivery{}, ErrNotDue
	}
	if !now.Before(d.ExpiresAt) {
		return Delivery{}, ErrExpired
	}
	if d.AttemptCount >= 3 {
		return Delivery{}, ErrExhausted
	}
	started := now.UTC()
	d.State, d.AttemptCount = DeliverySending, d.AttemptCount+1
	d.AttemptToken, d.StartedAt = &token, &started
	d.NextAttemptAt, d.FinishedAt = nil, nil
	d.UpdatedAt = started
	return d, nil
}

func (d Delivery) Finish(token uuid.UUID, result Result, now time.Time) (Delivery, error) {
	if !validTime(now) || d.State != DeliverySending || d.AttemptToken == nil || *d.AttemptToken != token {
		return Delivery{}, ErrConflict
	}
	if result.UpstreamStatus != nil && (*result.UpstreamStatus < 100 || *result.UpstreamStatus > 599) {
		return Delivery{}, ErrInvalid
	}
	if result.RetryAfterSeconds != nil && (*result.RetryAfterSeconds < 1 || *result.RetryAfterSeconds > 300) {
		result.RetryAfterSeconds = nil
	}
	finished := now.UTC()
	d.AttemptToken, d.FinishedAt, d.UpdatedAt = nil, &finished, finished
	d.NextAttemptAt, d.UpstreamStatus = nil, result.UpstreamStatus
	var last LastResult
	switch result.Kind {
	case ResultKindAccepted:
		d.State, last = DeliveryDelivered, ResultAccepted
	case ResultKindDefinitelyNotSentRetryable, ResultKindRateLimited:
		if result.Kind == ResultKindRateLimited {
			last = ResultRateLimited
		} else {
			last = ResultPreSendFailure
		}
		if d.AttemptCount >= 3 {
			d.State, last = DeliveryFailed, ResultExhausted
		} else {
			wait := time.Duration(d.AttemptCount*30) * time.Second
			if result.Kind == ResultKindRateLimited && result.RetryAfterSeconds != nil {
				wait = time.Duration(*result.RetryAfterSeconds) * time.Second
			}
			next := finished.Add(wait)
			if !next.Before(d.ExpiresAt) {
				d.State, last = DeliveryExpired, ResultDeadline
			} else {
				d.State, d.NextAttemptAt = DeliveryRetryWait, &next
			}
		}
	case ResultKindRejected:
		d.State, last = DeliveryFailed, ResultRejected
	case ResultKindUnknown:
		d.State, last = DeliveryUnknown, ResultAmbiguous
	default:
		return Delivery{}, ErrInvalid
	}
	if d.State == DeliveryRetryWait {
		d.StartedAt, d.FinishedAt = nil, nil
	}
	d.LastResult = &last
	return d, nil
}

func (d Delivery) Expire(now time.Time) (Delivery, error) {
	if !validTime(now) {
		return Delivery{}, ErrInvalid
	}
	if d.State != DeliveryPending && d.State != DeliveryRetryWait || now.Before(d.ExpiresAt) {
		return Delivery{}, ErrConflict
	}
	finished := now.UTC()
	last := ResultDeadline
	d.State, d.FinishedAt, d.LastResult, d.UpdatedAt = DeliveryExpired, &finished, &last, finished
	d.NextAttemptAt, d.AttemptToken = nil, nil
	return d, nil
}

func (d Delivery) RecoverSending(now time.Time) (Delivery, error) {
	if !validTime(now) || d.State != DeliverySending {
		return Delivery{}, ErrConflict
	}
	finished := now.UTC()
	last := ResultAmbiguous
	d.State, d.FinishedAt, d.LastResult, d.UpdatedAt = DeliveryUnknown, &finished, &last, finished
	d.AttemptToken = nil
	return d, nil
}

func (d Delivery) Cancel(reason LastResult, now time.Time) (Delivery, error) {
	if !validTime(now) || reason != ResultSourceCancelled && reason != ResultStageRemoved && reason != ResultUserResponse && reason != ResultRestoreReconciliation {
		return Delivery{}, ErrInvalid
	}
	if d.State != DeliveryPending && d.State != DeliveryRetryWait {
		return Delivery{}, ErrConflict
	}
	finished := now.UTC()
	d.State, d.FinishedAt, d.LastResult, d.UpdatedAt = DeliveryCancelled, &finished, &reason, finished
	d.NextAttemptAt = nil
	return d, nil
}

func InheritOccurrenceStop(notice Notification, delivery Delivery, siblings []Notification, now time.Time) (Notification, Delivery, error) {
	if !validTime(now) || delivery.State == DeliverySending {
		return Notification{}, Delivery{}, ErrInvalid
	}
	response := ResponseNone
	suppressed := false
	for _, sibling := range siblings {
		suppressed = suppressed || sibling.RestoreSuppressed
		if sibling.Response == ResponseSkip {
			response = ResponseSkip
		} else if sibling.Response == ResponseDeparted && response != ResponseSkip {
			response = ResponseDeparted
		}
	}
	notice.Response = response
	notice.RestoreSuppressed = suppressed
	if response == ResponseNone && !suppressed || delivery.State != DeliveryPending && delivery.State != DeliveryRetryWait {
		return notice, delivery, nil
	}
	reason := ResultUserResponse
	if suppressed {
		reason = ResultRestoreReconciliation
	}
	cancelled, err := delivery.Cancel(reason, now)
	if err != nil {
		return Notification{}, Delivery{}, err
	}
	return notice, cancelled, nil
}

func ReplanUnsentDelivery(delivery Delivery, plan StagePlan, planRevision int64, now time.Time) (Delivery, error) {
	if !validStagePlan(plan) || planRevision < 1 || !validTime(now) {
		return Delivery{}, ErrInvalid
	}
	if delivery.State != DeliveryPending && delivery.State != DeliveryRetryWait {
		return Delivery{}, ErrConflict
	}
	delivery.PlanRevision, delivery.DueAt, delivery.ExpiresAt = planRevision, plan.DueAt.UTC(), plan.ExpiresAt.UTC()
	delivery.UpdatedAt = now.UTC()
	if !now.Before(delivery.ExpiresAt) {
		return delivery.Expire(now.UTC())
	}
	if delivery.State == DeliveryRetryWait && delivery.NextAttemptAt != nil && !delivery.NextAttemptAt.Before(delivery.ExpiresAt) {
		finished := now.UTC()
		last := ResultDeadline
		delivery.State, delivery.FinishedAt, delivery.LastResult = DeliveryExpired, &finished, &last
		delivery.NextAttemptAt = nil
		delivery.UpdatedAt = finished
	}
	return delivery, nil
}

func ReturnUnsentReservation(delivery Delivery, token uuid.UUID, now time.Time) (Delivery, error) {
	if !validTime(now) || delivery.State != DeliverySending || delivery.AttemptToken == nil || *delivery.AttemptToken != token {
		return Delivery{}, ErrConflict
	}
	if delivery.AttemptCount < 1 {
		return Delivery{}, ErrInvalid
	}
	delivery.State, delivery.AttemptCount = DeliveryPending, delivery.AttemptCount-1
	delivery.NextAttemptAt, delivery.AttemptToken, delivery.StartedAt, delivery.FinishedAt = nil, nil, nil, nil
	delivery.UpdatedAt = now.UTC()
	return delivery, nil
}

func CancelSnoozeWindowCollapse(delivery Delivery, planRevision int64, now time.Time) (Delivery, error) {
	if !validTime(now) || planRevision < 1 || delivery.Sequence < 1 {
		return Delivery{}, ErrInvalid
	}
	if delivery.State != DeliveryPending && delivery.State != DeliveryRetryWait {
		return Delivery{}, ErrConflict
	}
	finished := now.UTC()
	last := ResultDeadline
	delivery.State, delivery.PlanRevision = DeliveryCancelled, planRevision
	delivery.NextAttemptAt, delivery.AttemptToken, delivery.StartedAt = nil, nil, nil
	delivery.FinishedAt, delivery.LastResult, delivery.UpdatedAt = &finished, &last, finished
	return delivery, nil
}

func validDeliveryState(state DeliveryState) bool {
	return state == DeliveryPending || state == DeliverySending || state == DeliveryRetryWait || state == DeliveryDelivered ||
		state == DeliveryUnknown || state == DeliveryFailed || state == DeliveryExpired || state == DeliveryCancelled
}

func validLastResult(result LastResult) bool {
	switch result {
	case ResultAccepted, ResultPreSendFailure, ResultRateLimited, ResultRejected, ResultAmbiguous, ResultExhausted,
		ResultDeadline, ResultSourceCancelled, ResultStageRemoved, ResultUserResponse, ResultRestoreReconciliation:
		return true
	default:
		return false
	}
}

func validTime(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }
