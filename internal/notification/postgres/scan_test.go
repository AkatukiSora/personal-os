package postgres

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

type scanValues []any

func (values scanValues) Scan(dest ...any) error {
	if len(values) != len(dest) {
		return fmt.Errorf("scan values=%d destinations=%d", len(values), len(dest))
	}
	for index, value := range values {
		target := reflect.ValueOf(dest[index])
		if target.Kind() != reflect.Pointer || target.IsNil() {
			return fmt.Errorf("destination %d is not a non-nil pointer", index)
		}
		target = target.Elem()
		if value == nil {
			target.SetZero()
			continue
		}
		source := reflect.ValueOf(value)
		if !source.Type().AssignableTo(target.Type()) {
			return fmt.Errorf("value %d has type %s; destination has type %s", index, source.Type(), target.Type())
		}
		target.Set(source)
	}
	return nil
}

// Contract: database timestamps are normalized before strict domain restoration.
// Why: pgx can return timestamptz in a non-UTC location, which domain validation rejects.
// Risk: a read path returning ErrInvalid can make persisted notifications and deliveries unavailable.
func TestScannersNormalizeNonUTCDatabaseTimes(t *testing.T) {
	local := time.FixedZone("test-local", 9*60*60)
	dueAt := time.Date(2026, time.December, 28, 17, 0, 0, 0, local)
	expiresAt := dueAt.Add(time.Hour)
	updatedAt := dueAt.Add(-time.Minute)
	snoozeSequence := int32(0)
	lastResult := "rate_limited"

	notice, err := scanNotification(scanValues{
		"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002",
		"calendar", "occurrence", "event_start", int64(1), dueAt, expiresAt, "active", nil,
		"none", int64(0), &snoozeSequence, false, nil, nil, nil, nil, updatedAt,
	})
	if err != nil {
		t.Fatalf("scan notification with non-UTC database times: %v", err)
	}
	if notice.DueAt.Location() != time.UTC || notice.ExpiresAt.Location() != time.UTC || notice.UpdatedAt.Location() != time.UTC {
		t.Fatalf("notification times were not normalized to UTC: due=%s expiry=%s updated=%s", notice.DueAt.Location(), notice.ExpiresAt.Location(), notice.UpdatedAt.Location())
	}

	notificationID := "00000000-0000-4000-8000-000000000001"
	delivery, err := scanDelivery(scanValues{
		"00000000-0000-4000-8000-000000000003", notificationID, int32(0), int64(1),
		dueAt, expiresAt, "retry_wait", int32(1), &updatedAt, nil, nil, nil,
		&lastResult, nil, updatedAt,
	})
	if err != nil {
		t.Fatalf("scan delivery with non-UTC database times: %v", err)
	}
	if delivery.DueAt.Location() != time.UTC || delivery.ExpiresAt.Location() != time.UTC || delivery.UpdatedAt.Location() != time.UTC ||
		delivery.NextAttemptAt == nil || delivery.NextAttemptAt.Location() != time.UTC {
		t.Fatalf("delivery times were not normalized to UTC: due=%s expiry=%s updated=%s next=%v",
			delivery.DueAt.Location(), delivery.ExpiresAt.Location(), delivery.UpdatedAt.Location(), delivery.NextAttemptAt)
	}
}
