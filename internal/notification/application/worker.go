package application

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	"github.com/google/uuid"
)

const (
	cycleDeliveryLimit = 20
	scanPageSize       = 100
	operationTimeout   = 5 * time.Second
)

type Clock interface{ Now() time.Time }

type MessageKind string

const (
	MessageReminder MessageKind = "reminder"
	MessageTest     MessageKind = "test"
)

type DeliveryMessage struct {
	Kind       MessageKind
	DeliveryID uuid.UUID
	Stage      notificationdomain.Stage
	DueAt      time.Time
	ExpiresAt  time.Time
}

type Sender interface {
	Send(context.Context, DeliveryMessage) notificationdomain.Result
}

type DeliveryClaim struct {
	Notification notificationdomain.Notification
	Delivery     notificationdomain.Delivery
}

type Revalidation struct {
	Allowed       bool
	PlanState     notificationdomain.PlanState
	BlockedReason *notificationdomain.BlockedReason
	Plan          *notificationdomain.StagePlan
	DeliveryPlan  *notificationdomain.StagePlan
	CancelReason  notificationdomain.LastResult
}

type ScanProgress struct {
	HasMore         bool
	LastCompletedAt *time.Time
}

type Control struct {
	Revision int64
	Paused   bool
}

type ActionRequest struct {
	NotificationID           uuid.UUID
	Action                   notificationdomain.Action
	ExpectedResponseRevision int64
	ExpectedPlanRevision     int64
	ExpectedDeliverySequence int32
}

type ActionResult struct {
	Notification notificationdomain.Notification
	Delivery     notificationdomain.Delivery
	Idempotent   bool
}

type PageCursor struct {
	Priority       int32
	DueAt          time.Time
	NotificationID uuid.UUID
}

type NotificationRow struct {
	Priority     int32
	Notification notificationdomain.Notification
	Delivery     notificationdomain.Delivery
	Summary      string
	StartAt      *time.Time
	EndAt        *time.Time
	CurrentPlan  OccurrencePlan
}

type NotificationPage struct {
	Rows                []NotificationRow
	AsOf                time.Time
	Control             Control
	LastScanCompletedAt *time.Time
	ScanHasMore         bool
	LastScanResult      string
	Next                *PageCursor
}

type Repository interface {
	RecoverSending(context.Context, time.Time) error
	ExpireDue(context.Context, time.Time) error
	ClaimDue(context.Context, time.Time, int) ([]DeliveryClaim, error)
	Revalidate(context.Context, DeliveryClaim, time.Time) (Revalidation, error)
	ReleaseUnsent(context.Context, DeliveryClaim, Revalidation, time.Time) error
	Finish(context.Context, DeliveryClaim, notificationdomain.Result, time.Time) error
	ApplyNextPlanPage(context.Context, time.Time, int, func([]PlanCandidate, time.Time) ([]OccurrencePlan, error)) (ScanProgress, error)
	SetPaused(context.Context, int64, bool, time.Time) (Control, error)
	ApplyAction(context.Context, ActionRequest, time.Time) (ActionResult, error)
	ReconcileRestore(context.Context, time.Time) error
	ReadPage(context.Context, *PageCursor, time.Time) (NotificationPage, error)
}

type Worker struct {
	clock       Clock
	repository  Repository
	sender      Sender
	restoreMode bool
	cycleMu     sync.Mutex
	gate        chan struct{}
	cycleFailed atomic.Bool
}

func NewWorker(clock Clock, repository Repository, sender Sender, restoreMode bool) (*Worker, error) {
	if clock == nil || repository == nil {
		return nil, notificationdomain.ErrInvalid
	}
	return &Worker{clock: clock, repository: repository, sender: sender, restoreMode: restoreMode, gate: make(chan struct{}, 1)}, nil
}

func (w *Worker) Cycle(ctx context.Context) (cycleErr error) {
	defer func() { w.cycleFailed.Store(cycleErr != nil) }()
	w.cycleMu.Lock()
	defer w.cycleMu.Unlock()
	now := w.clock.Now().UTC()
	if now.IsZero() {
		return notificationdomain.ErrInvalid
	}
	if w.restoreMode {
		operationCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		defer cancel()
		return w.repository.ReconcileRestore(operationCtx, now)
	}
	operationCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	err := w.repository.RecoverSending(operationCtx, now)
	cancel()
	if err != nil {
		return err
	}
	operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
	err = w.repository.ExpireDue(operationCtx, now)
	cancel()
	if err != nil {
		return err
	}
	if w.sender != nil {
		operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
		claims, err := w.repository.ClaimDue(operationCtx, now, cycleDeliveryLimit)
		cancel()
		if err != nil {
			return err
		}
		for _, claim := range claims {
			if err := w.acquireGate(ctx); err != nil {
				return err
			}
			checkAt := w.clock.Now().UTC()
			operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
			check, err := w.repository.Revalidate(operationCtx, claim, checkAt)
			cancel()
			if err != nil {
				w.releaseGate()
				return err
			}
			if !check.Allowed {
				operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
				err = w.repository.ReleaseUnsent(operationCtx, claim, check, w.clock.Now().UTC())
				cancel()
				w.releaseGate()
				if err != nil {
					return err
				}
				continue
			}
			message := DeliveryMessage{
				Kind: MessageReminder, DeliveryID: claim.Delivery.ID, Stage: claim.Notification.Stage,
				DueAt: claim.Delivery.DueAt, ExpiresAt: claim.Delivery.ExpiresAt,
			}
			sendCtx, sendCancel := context.WithTimeout(ctx, operationTimeout)
			result := w.sender.Send(sendCtx, message)
			sendCancel()
			operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
			err = w.repository.Finish(operationCtx, claim, result, w.clock.Now().UTC())
			cancel()
			w.releaseGate()
			if err != nil {
				return err
			}
		}
	}
	operationCtx, cancel = context.WithTimeout(ctx, operationTimeout)
	_, err = w.repository.ApplyNextPlanPage(operationCtx, w.clock.Now().UTC(), scanPageSize, planCandidatePage)
	cancel()
	return err
}

func (w *Worker) Pause(ctx context.Context, expectedRevision int64) (Control, error) {
	return w.setPaused(ctx, expectedRevision, true)
}

func (w *Worker) Resume(ctx context.Context, expectedRevision int64, confirm bool) (Control, error) {
	if !confirm {
		return Control{}, notificationdomain.ErrInvalid
	}
	if w.restoreMode || w.sender == nil {
		return Control{}, notificationdomain.ErrConflict
	}
	return w.setPaused(ctx, expectedRevision, false)
}

func (w *Worker) ApplyAction(ctx context.Context, request ActionRequest) (ActionResult, error) {
	if w.restoreMode || request.NotificationID == uuid.Nil || request.ExpectedResponseRevision < 0 ||
		request.ExpectedPlanRevision < 1 || request.ExpectedDeliverySequence < 0 {
		return ActionResult{}, notificationdomain.ErrInvalid
	}
	if err := w.acquireGate(ctx); err != nil {
		return ActionResult{}, err
	}
	defer w.releaseGate()
	operationCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return w.repository.ApplyAction(operationCtx, request, w.clock.Now().UTC())
}

func (w *Worker) Page(ctx context.Context, after *PageCursor) (NotificationPage, error) {
	if after != nil && (after.Priority < 0 || after.Priority > 3 || after.DueAt.IsZero() || after.NotificationID == uuid.Nil) {
		return NotificationPage{}, notificationdomain.ErrInvalid
	}
	if err := w.acquireGate(ctx); err != nil {
		return NotificationPage{}, err
	}
	defer w.releaseGate()
	operationCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	now := w.clock.Now().UTC()
	if now.IsZero() {
		return NotificationPage{}, notificationdomain.ErrInvalid
	}
	page, err := w.repository.ReadPage(operationCtx, after, now)
	if err != nil {
		return NotificationPage{}, err
	}
	page.AsOf = now
	if w.cycleFailed.Load() {
		page.LastScanResult = "failed"
	}
	return page, nil
}

func (w *Worker) setPaused(ctx context.Context, expectedRevision int64, paused bool) (Control, error) {
	if expectedRevision < 1 {
		return Control{}, notificationdomain.ErrInvalid
	}
	if err := w.acquireGate(ctx); err != nil {
		return Control{}, err
	}
	defer w.releaseGate()
	operationCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return w.repository.SetPaused(operationCtx, expectedRevision, paused, w.clock.Now().UTC())
}

func (w *Worker) acquireGate(ctx context.Context) error {
	select {
	case w.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Worker) releaseGate() { <-w.gate }

func planCandidatePage(candidates []PlanCandidate, now time.Time) ([]OccurrencePlan, error) {
	plans := make([]OccurrencePlan, 0, len(candidates))
	for _, candidate := range candidates {
		plan, err := PlanOccurrence(candidate, now)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, nil
}
