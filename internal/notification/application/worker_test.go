package application

import (
	"context"
	"testing"
	"time"

	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type workerClock struct{ now time.Time }

func (c *workerClock) Now() time.Time { return c.now }

type memoryWorkerRepository struct {
	claim       DeliveryClaim
	paused      bool
	revision    int64
	scanCalls   int
	restored    bool
	page        NotificationPage
	readPageNow time.Time
}

func (r *memoryWorkerRepository) RecoverSending(_ context.Context, now time.Time) error {
	if r.claim.Delivery.State == notificationdomain.DeliverySending {
		updated, err := r.claim.Delivery.RecoverSending(now)
		r.claim.Delivery = updated
		return err
	}
	return nil
}

func (r *memoryWorkerRepository) ExpireDue(_ context.Context, now time.Time) error {
	if (r.claim.Delivery.State == notificationdomain.DeliveryPending || r.claim.Delivery.State == notificationdomain.DeliveryRetryWait) && !now.Before(r.claim.Delivery.ExpiresAt) {
		updated, err := r.claim.Delivery.Expire(now)
		r.claim.Delivery = updated
		return err
	}
	return nil
}

func (r *memoryWorkerRepository) ClaimDue(_ context.Context, now time.Time, limit int) ([]DeliveryClaim, error) {
	if limit != cycleDeliveryLimit || r.paused || r.claim.Notification.State != notificationdomain.PlanActive || r.claim.Notification.Response != notificationdomain.ResponseNone || r.claim.Notification.RestoreSuppressed {
		return nil, nil
	}
	claimed, err := r.claim.Delivery.Claim(uuid.New(), now)
	if err != nil {
		if err == notificationdomain.ErrNotDue || err == notificationdomain.ErrExpired || err == notificationdomain.ErrExhausted || err == notificationdomain.ErrTerminal {
			return nil, nil
		}
		return nil, err
	}
	r.claim.Delivery = claimed
	r.claim.Notification.PlanRevision = claimed.PlanRevision
	return []DeliveryClaim{{Notification: r.claim.Notification, Delivery: claimed}}, nil
}

func (r *memoryWorkerRepository) Revalidate(context.Context, DeliveryClaim, time.Time) (Revalidation, error) {
	return Revalidation{Allowed: !r.paused, PlanState: notificationdomain.PlanActive}, nil
}

func (r *memoryWorkerRepository) ReleaseUnsent(_ context.Context, claim DeliveryClaim, _ Revalidation, now time.Time) error {
	if r.claim.Delivery.AttemptToken == nil || claim.Delivery.AttemptToken == nil || *r.claim.Delivery.AttemptToken != *claim.Delivery.AttemptToken {
		return notificationdomain.ErrConflict
	}
	r.claim.Delivery.State = notificationdomain.DeliveryPending
	r.claim.Delivery.AttemptCount--
	r.claim.Delivery.AttemptToken, r.claim.Delivery.StartedAt, r.claim.Delivery.FinishedAt = nil, nil, nil
	r.claim.Delivery.NextAttemptAt, r.claim.Delivery.UpdatedAt = nil, now
	return nil
}

func (r *memoryWorkerRepository) Finish(_ context.Context, claim DeliveryClaim, result notificationdomain.Result, now time.Time) error {
	updated, err := r.claim.Delivery.Finish(*claim.Delivery.AttemptToken, result, now)
	if err == nil {
		r.claim.Delivery = updated
	}
	return err
}

func (r *memoryWorkerRepository) ApplyNextPlanPage(_ context.Context, _ time.Time, limit int, _ func([]PlanCandidate, time.Time) ([]OccurrencePlan, error)) (ScanProgress, error) {
	if limit != scanPageSize {
		return ScanProgress{}, notificationdomain.ErrInvalid
	}
	r.scanCalls++
	return ScanProgress{}, nil
}

func (r *memoryWorkerRepository) SetPaused(_ context.Context, expected int64, paused bool, _ time.Time) (Control, error) {
	if expected != r.revision {
		return Control{}, notificationdomain.ErrConflict
	}
	r.paused = paused
	r.revision++
	return Control{Revision: r.revision, Paused: paused}, nil
}

func (r *memoryWorkerRepository) ApplyAction(context.Context, ActionRequest, time.Time) (ActionResult, error) {
	return ActionResult{}, notificationdomain.ErrConflict
}

func (r *memoryWorkerRepository) ReadPage(_ context.Context, _ *PageCursor, now time.Time) (NotificationPage, error) {
	r.readPageNow = now
	return r.page, nil
}

func (r *memoryWorkerRepository) ReconcileRestore(context.Context, time.Time) error {
	r.restored = true
	r.paused = true
	return nil
}

type fakeSender struct {
	calls  int
	result notificationdomain.Result
}

func (s *fakeSender) Send(_ context.Context, message DeliveryMessage) notificationdomain.Result {
	s.calls++
	if message.Kind != MessageReminder || message.DeliveryID == uuid.Nil {
		return notificationdomain.Result{Kind: notificationdomain.ResultKindUnknown}
	}
	return s.result
}

// Contract: the notification service returns the current control and scan state with its page.
// Why: the Web screen must not infer saved state from an unavailable or empty notification list.
// Risk: losing the control snapshot could offer actions with stale revisions or hide a failed scan.
func TestWorkerReturnsNotificationPageFromRepository(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	want := NotificationPage{
		Control: Control{Revision: 4, Paused: true}, LastScanCompletedAt: &now,
		ScanHasMore: true, LastScanResult: "ok",
	}
	repository := &memoryWorkerRepository{revision: 4, page: want}
	worker, err := NewWorker(&workerClock{now: now}, repository, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := worker.Page(context.Background(), nil)
	if err != nil || got.AsOf != now || repository.readPageNow != now || got.Control != want.Control || got.ScanHasMore != want.ScanHasMore || got.LastScanResult != want.LastScanResult ||
		got.LastScanCompletedAt == nil || !got.LastScanCompletedAt.Equal(now) {
		t.Fatalf("Page() = %#v, %v; want %#v", got, err, want)
	}
}

// Contract: A worker without a configured sender keeps due reminders pending while planning continues.
// Why: Core and Web work must remain usable while external delivery is disabled.
// Risk: A missing sender must never be replaced by a fake successful delivery or a reserved attempt.
func TestWorkerWithoutSenderKeepsDueDeliveryPending(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event"}
	notice, delivery, err := notificationdomain.NewNotification(key, notificationdomain.StagePlan{
		Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(2 * time.Minute),
	}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	repository := &memoryWorkerRepository{claim: DeliveryClaim{Notification: notice, Delivery: delivery}, revision: 1}
	worker, err := NewWorker(&workerClock{now: now}, repository, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.claim.Delivery.State != notificationdomain.DeliveryPending || repository.claim.Delivery.AttemptCount != 0 || repository.scanCalls != 1 {
		t.Fatal("a senderless worker reserved a delivery or stopped planning")
	}
}

// Contract: senderless and restore-mode workers reject resume as a state conflict.
// Why: pausing remains safe to expose while this build has no production sender.
// Risk: reporting a disabled resume as malformed input hides a genuine state conflict from the owner.
func TestWorkerResumeRejectsUnavailableDeliveryAsConflict(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	repository := &memoryWorkerRepository{revision: 1}
	withoutSender, err := NewWorker(&workerClock{now: now}, repository, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withoutSender.Resume(context.Background(), 1, true); err != notificationdomain.ErrConflict {
		t.Fatalf("senderless resume error = %v, want conflict", err)
	}
	sender := &fakeSender{}
	restoreWorker, err := NewWorker(&workerClock{now: now}, repository, sender, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreWorker.Resume(context.Background(), 1, true); err != notificationdomain.ErrConflict {
		t.Fatalf("restore-mode resume error = %v, want conflict", err)
	}
	if _, err := restoreWorker.Resume(context.Background(), 1, false); err != notificationdomain.ErrInvalid {
		t.Fatalf("unconfirmed resume error = %v, want invalid", err)
	}
}

// Contract: A provider result that cannot establish acceptance is sent once and never reclaimed for retry.
// Why: The provider may have accepted a request before the response was lost.
// Risk: Retrying an ambiguous request can duplicate a private reminder.
func TestWorkerQuarantinesUnknownResultInsteadOfSendingAgain(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event"}
	notice, delivery, err := notificationdomain.NewNotification(key, notificationdomain.StagePlan{
		Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(2 * time.Minute),
	}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	repository := &memoryWorkerRepository{claim: DeliveryClaim{Notification: notice, Delivery: delivery}, revision: 1}
	sender := &fakeSender{result: notificationdomain.Result{Kind: notificationdomain.ResultKindUnknown}}
	worker, err := NewWorker(&workerClock{now: now}, repository, sender, false)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := worker.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if sender.calls != 1 || repository.claim.Delivery.State != notificationdomain.DeliveryUnknown || repository.scanCalls != 2 {
		t.Fatal("unknown delivery was resent or worker stopped scanning")
	}
}

// Contract: Restore mode reconciles delivery state and never claims or sends a reminder.
// Why: A database backup can contain stale paused=false and pending rows.
// Risk: Starting a worker against restored state can repeat already accepted reminders.
func TestWorkerRestoreModeRunsOnlyDatabaseReconciliation(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event"}
	notice, delivery, err := notificationdomain.NewNotification(key, notificationdomain.StagePlan{
		Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(time.Minute),
	}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	repository := &memoryWorkerRepository{claim: DeliveryClaim{Notification: notice, Delivery: delivery}, revision: 1}
	sender := &fakeSender{result: notificationdomain.Result{Kind: notificationdomain.ResultKindAccepted}}
	worker, err := NewWorker(&workerClock{now: now}, repository, sender, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !repository.restored || sender.calls != 0 || repository.scanCalls != 0 {
		t.Fatal("restore mode started delivery or planner work")
	}
}
