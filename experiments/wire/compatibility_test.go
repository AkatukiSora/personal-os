package wire_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	wirev1 "github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v1"
	wirev2 "github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v2"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"google.golang.org/protobuf/proto"
)

// Why: Old consumers must survive fields and enum values introduced by a newer producer.
// Risk: A deployment split across versions could lose event meaning or reject messages.
// Contract: P-WIRE-PROTO-01; removed field numbers remain reserved and are never reused.
func TestProtobufEvolutionPreservesUnknownFieldsAndValues(t *testing.T) {
	newer := &wirev2.EvolutionEvent{
		Id:             "event-new-v2",
		Source:         "/synthetic/source",
		Classification: wirev2.Classification_CLASSIFICATION_CONFIDENTIAL,
		NewLabel:       "synthetic-label",
	}
	encodedNewer, err := proto.Marshal(newer)
	if err != nil {
		t.Fatal(err)
	}

	var older wirev1.EvolutionEvent
	if err := proto.Unmarshal(encodedNewer, &older); err != nil {
		t.Fatal(err)
	}
	if int32(older.Classification) != int32(wirev2.Classification_CLASSIFICATION_CONFIDENTIAL) {
		t.Fatalf("unknown enum value changed: got %d", older.Classification)
	}
	if len(older.ProtoReflect().GetUnknown()) == 0 {
		t.Fatal("new field was not retained as an unknown field")
	}

	forwarded, err := proto.Marshal(&older)
	if err != nil {
		t.Fatal(err)
	}
	var newerAgain wirev2.EvolutionEvent
	if err := proto.Unmarshal(forwarded, &newerAgain); err != nil {
		t.Fatal(err)
	}
	if newerAgain.NewLabel != newer.NewLabel || newerAgain.Classification != newer.Classification {
		t.Fatalf("new schema did not recover values: got label %q and classification %d", newerAgain.NewLabel, newerAgain.Classification)
	}

	oldWithRemovedField := &wirev1.EvolutionEvent{LegacyNote: "synthetic-retired-value"}
	encodedOld, err := proto.Marshal(oldWithRemovedField)
	if err != nil {
		t.Fatal(err)
	}
	var newerWithoutField wirev2.EvolutionEvent
	if err := proto.Unmarshal(encodedOld, &newerWithoutField); err != nil {
		t.Fatal(err)
	}
	if len(newerWithoutField.ProtoReflect().GetUnknown()) == 0 {
		t.Fatal("removed field was not retained as unknown data")
	}
	backwarded, err := proto.Marshal(&newerWithoutField)
	if err != nil {
		t.Fatal(err)
	}
	var olderAgain wirev1.EvolutionEvent
	if err := proto.Unmarshal(backwarded, &olderAgain); err != nil {
		t.Fatal(err)
	}
	if olderAgain.LegacyNote != oldWithRemovedField.LegacyNote {
		t.Fatalf("old schema did not recover removed field: got %q", olderAgain.LegacyNote)
	}
}

// Why: Standard JSON readers must be measured as the zero-dependency compatibility baseline.
// Risk: A reader could reject additive fields or discard a future string value.
// Contract: P-WIRE-JSON-01; encoding/json ignores unknown object keys and preserves string values.
func TestStandardJSONUnknownFieldsAreIgnored(t *testing.T) {
	type oldReader struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	type newReader struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		NewLabel string `json:"new_label"`
	}

	var oldVersion oldReader
	if err := json.Unmarshal([]byte(`{"id":"synthetic-1","status":"future-status","new_label":"added"}`), &oldVersion); err != nil {
		t.Fatalf("old reader rejected an added field: %v", err)
	}
	if oldVersion.ID != "synthetic-1" || oldVersion.Status != "future-status" {
		t.Fatalf("old reader changed known values: %#v", oldVersion)
	}

	var newVersion newReader
	if err := json.Unmarshal([]byte(`{"id":"synthetic-1","status":"active","legacy_note":"retired"}`), &newVersion); err != nil {
		t.Fatalf("new reader rejected a removed field: %v", err)
	}
	if newVersion.ID != "synthetic-1" || newVersion.Status != "active" {
		t.Fatalf("new reader changed known values: %#v", newVersion)
	}
}

// Why: Public event identity and tracing metadata must survive serialization.
// Risk: Consumers could deduplicate unrelated events or lose classification and schema context.
// Contract: P-WIRE-CE-01; CloudEvents source/id identify the event and extensions carry trace/version metadata.
func TestCloudEventEnvelopeRoundTrip(t *testing.T) {
	occurredAt := time.Date(2026, time.December, 7, 1, 0, 0, 0, time.UTC)
	event := cloudevents.NewEvent()
	event.SetID("synthetic-event-42")
	event.SetSource("/personal-os/contexts/observation")
	event.SetType("personal.observation.device.foreground-changed.v1")
	event.SetSubject("device/synthetic-7")
	event.SetTime(occurredAt)
	event.SetDataSchema("https://schemas.example.test/observation.v1.json")
	event.SetExtension("correlationid", "synthetic-correlation-9")
	event.SetExtension("causationid", "synthetic-command-3")
	event.SetExtension("aggregateversion", uint64(8))
	event.SetExtension("classification", "personal")
	if err := event.SetData("application/json", map[string]any{"activity": "synthetic"}); err != nil {
		t.Fatal(err)
	}
	if err := event.Validate(); err != nil {
		t.Fatalf("CloudEvent failed validation: %v", err)
	}

	encoded, err := event.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded cloudevents.Event
	if err := decoded.UnmarshalJSON(encoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded CloudEvent failed validation: %v", err)
	}
	if decoded.ID() != event.ID() || decoded.Source() != event.Source() || decoded.Type() != event.Type() || decoded.Subject() != event.Subject() || decoded.DataSchema() != event.DataSchema() || !decoded.Time().Equal(occurredAt) {
		t.Fatalf("CloudEvent context changed after round trip: %#v", decoded.Context)
	}
	for key, want := range map[string]string{
		"correlationid":    "synthetic-correlation-9",
		"causationid":      "synthetic-command-3",
		"aggregateversion": "8",
		"classification":   "personal",
	} {
		if got := fmt.Sprint(decoded.Extensions()[key]); got != want {
			t.Errorf("extension %s: got %q, want %q", key, got, want)
		}
	}
}
