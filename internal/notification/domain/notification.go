package domain

import (
	"math"
	"time"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type PlanState string

const (
	PlanActive    PlanState = "active"
	PlanBlocked   PlanState = "blocked"
	PlanCancelled PlanState = "cancelled"
)

type Response string

const (
	ResponseNone      Response = "none"
	ResponseSeen      Response = "seen"
	ResponsePreparing Response = "preparing"
	ResponseDeparted  Response = "departed"
	ResponseSkip      Response = "skip"
)

type Action string

const (
	ActionSeen      Action = "seen"
	ActionPreparing Action = "preparing"
	ActionDeparted  Action = "departed"
	ActionSkip      Action = "skip"
	ActionSnooze    Action = "snooze"
)

type ActionRecord struct {
	Action           Action
	ResponseRevision int64
	PlanRevision     int64
	DeliverySequence int32
}

type Notification struct {
	ID                uuid.UUID
	Key               planningdomain.OccurrenceKey
	Stage             Stage
	PlanRevision      int64
	DueAt             time.Time
	ExpiresAt         time.Time
	State             PlanState
	BlockedReason     *BlockedReason
	Response          Response
	ResponseRevision  int64
	SnoozeSequence    int32
	RestoreSuppressed bool
	LastAction        *ActionRecord
	UpdatedAt         time.Time
}

func NewNotification(key planningdomain.OccurrenceKey, plan StagePlan, blocked *BlockedReason, now time.Time) (Notification, Delivery, error) {
	if _, err := planningdomain.NewOccurrenceKey(key); err != nil || !validStagePlan(plan) || !validTime(now) || !validBlockedReason(blocked) {
		return Notification{}, Delivery{}, ErrInvalid
	}
	id := uuid.New()
	notice := Notification{
		ID: id, Key: key, Stage: plan.Stage, PlanRevision: 1, DueAt: plan.DueAt.UTC(), ExpiresAt: plan.ExpiresAt.UTC(),
		State: PlanActive, Response: ResponseNone, UpdatedAt: now.UTC(),
	}
	if blocked != nil {
		reason := *blocked
		notice.State, notice.BlockedReason = PlanBlocked, &reason
	}
	delivery, err := NewDelivery(uuid.New(), id, 0, notice.PlanRevision, plan.DueAt, plan.ExpiresAt, now)
	if err != nil {
		return Notification{}, Delivery{}, err
	}
	return notice, delivery, nil
}

func RestoreNotification(notice Notification) (Notification, error) {
	if _, err := planningdomain.NewOccurrenceKey(notice.Key); err != nil || notice.ID == uuid.Nil || !validStage(notice.Stage) ||
		notice.PlanRevision < 1 || !validTime(notice.DueAt) || !validTime(notice.ExpiresAt) || !notice.DueAt.Before(notice.ExpiresAt) ||
		!validTime(notice.UpdatedAt) || !validPlanState(notice.State) || !validResponse(notice.Response) ||
		notice.ResponseRevision < 0 || notice.SnoozeSequence < 0 || notice.SnoozeSequence > 10 || !validBlockedReason(notice.BlockedReason) {
		return Notification{}, ErrInvalid
	}
	if notice.State == PlanBlocked && notice.BlockedReason == nil || notice.State != PlanBlocked && notice.BlockedReason != nil {
		return Notification{}, ErrInvalid
	}
	if notice.LastAction == nil && notice.ResponseRevision != 0 || notice.LastAction != nil &&
		(!validAction(notice.LastAction.Action) || notice.LastAction.ResponseRevision < 0 ||
			notice.LastAction.ResponseRevision >= notice.ResponseRevision || notice.LastAction.ResponseRevision+1 != notice.ResponseRevision ||
			notice.LastAction.PlanRevision < 1 || notice.LastAction.DeliverySequence < 0) {
		return Notification{}, ErrInvalid
	}
	notice.DueAt, notice.ExpiresAt, notice.UpdatedAt = notice.DueAt.UTC(), notice.ExpiresAt.UTC(), notice.UpdatedAt.UTC()
	return notice, nil
}

func (n Notification) Replan(plan StagePlan, blocked *BlockedReason, now time.Time) (Notification, error) {
	if !validStagePlan(plan) || plan.Stage != n.Stage || !validTime(now) || !validBlockedReason(blocked) {
		return Notification{}, ErrInvalid
	}
	changed := !n.DueAt.Equal(plan.DueAt) || !n.ExpiresAt.Equal(plan.ExpiresAt)
	if changed && n.PlanRevision == math.MaxInt64 {
		return Notification{}, ErrConflict
	}
	if changed {
		n.PlanRevision++
		n.DueAt, n.ExpiresAt = plan.DueAt.UTC(), plan.ExpiresAt.UTC()
	}
	if blocked == nil {
		n.State, n.BlockedReason = PlanActive, nil
	} else {
		reason := *blocked
		n.State, n.BlockedReason = PlanBlocked, &reason
	}
	n.UpdatedAt = now.UTC()
	return n, nil
}

func validStagePlan(plan StagePlan) bool {
	return validStage(plan.Stage) && validTime(plan.DueAt) && validTime(plan.ExpiresAt) && plan.DueAt.Before(plan.ExpiresAt)
}

func validStage(stage Stage) bool {
	return stage == StagePreparation || stage == StageDeparture || stage == StageEventStart
}

func validPlanState(state PlanState) bool {
	return state == PlanActive || state == PlanBlocked || state == PlanCancelled
}

func validAction(action Action) bool {
	return action == ActionSeen || action == ActionPreparing || action == ActionDeparted || action == ActionSkip || action == ActionSnooze
}

func validResponse(response Response) bool {
	return response == ResponseNone || response == ResponseSeen || response == ResponsePreparing || response == ResponseDeparted || response == ResponseSkip
}

func validBlockedReason(reason *BlockedReason) bool {
	if reason == nil {
		return true
	}
	switch *reason {
	case BlockedSourceUnavailable, BlockedCalendarUnselected, BlockedLookupUnknown, BlockedStale,
		BlockedFutureConfirmation, BlockedGenerationMismatch, BlockedNeedsInput:
		return true
	default:
		return false
	}
}
