package wire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	wire "github.com/AkatukiSora/personal-os/experiments/wire"
	wirev1 "github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v1"
	"github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v1/wirev1connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Why: Generated Go clients must deliver exact Observation fields through Connect.
// Risk: Serialization or handler mapping could silently drop or alter trace, classification, schema, or payload data.
// Contract: P-WIRE-API-01; Query, Command, and Observation use a generated Connect client over HTTP/1.1.
func TestGoConnectConsumerUsesQueryCommandAndObservation(t *testing.T) {
	server := httptest.NewServer(wire.NewFixtureHandler())
	defer server.Close()

	httpClient := server.Client()
	transport := connecthttp.NewTransport(httpClient, server.URL)
	client := wirev1connect.NewWireServiceClient(connect.NewClient(transport))
	ctx := context.Background()

	query, err := client.Query(ctx, &wirev1.QueryRequest{AggregateId: "synthetic-aggregate-7", CorrelationId: "synthetic-correlation-1"})
	if err != nil {
		t.Fatal(err)
	}
	if query.AggregateId != "synthetic-aggregate-7" || query.AggregateVersion != 0 || query.CorrelationId != "synthetic-correlation-1" {
		t.Fatalf("unexpected initial query response: %+v", query)
	}

	command, err := client.Command(ctx, &wirev1.CommandRequest{
		AggregateId:     query.AggregateId,
		ExpectedVersion: query.AggregateVersion,
		IdempotencyKey:  "synthetic-command-key-1",
		CorrelationId:   "synthetic-correlation-1",
		CausationId:     "synthetic-capture-1",
		Action:          "acknowledge",
	})
	if err != nil {
		t.Fatal(err)
	}
	if command.AggregateVersion != 1 || command.Duplicate {
		t.Fatalf("unexpected command response: %+v", command)
	}
	if _, err := client.Command(ctx, &wirev1.CommandRequest{
		AggregateId:     query.AggregateId,
		ExpectedVersion: 0,
		IdempotencyKey:  "synthetic-stale-command-key",
		Action:          "acknowledge",
	}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("stale expected_version returned %v, want FailedPrecondition", err)
	}

	wantObservation := &wirev1.Observation{
		Id:               "synthetic-observation-1",
		Source:           "/synthetic/collector",
		Type:             "personal.observation.device.foreground-changed.v1",
		Subject:          "device/synthetic-7",
		Time:             "2026-12-07T01:00:00Z",
		CorrelationId:    "synthetic-correlation-1",
		CausationId:      "synthetic-capture-1",
		AggregateVersion: 1,
		Classification:   wirev1.Classification_CLASSIFICATION_PERSONAL,
		Dataschema:       "https://schemas.example.test/observation.v1.json",
		Data:             []byte(`{"activity":"synthetic"}`),
	}
	sentObservation := proto.Clone(wantObservation).(*wirev1.Observation)
	observation, err := client.Observe(ctx, &wirev1.ObserveRequest{Observation: sentObservation})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Id != "synthetic-observation-1" || observation.AggregateVersion != 1 {
		t.Fatalf("unexpected observation response: %+v", observation)
	}
	recordedResponse, err := httpClient.Get(server.URL + "/fixture/observations/synthetic-observation-1")
	if err != nil {
		t.Fatal(err)
	}
	defer recordedResponse.Body.Close()
	if recordedResponse.StatusCode != http.StatusOK {
		t.Fatalf("recorded observation status: got %d, want %d", recordedResponse.StatusCode, http.StatusOK)
	}
	recordedBody, err := io.ReadAll(recordedResponse.Body)
	if err != nil {
		t.Fatal(err)
	}
	var receivedObservation wirev1.Observation
	if err := protojson.Unmarshal(recordedBody, &receivedObservation); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(&receivedObservation, wantObservation) {
		t.Fatalf("fixture received observation %v, want %v", &receivedObservation, wantObservation)
	}
}

// Why: Standard HTTP and JSON must be measured against the generated Connect client on the same operations.
// Risk: Choosing a transport could add schema and handler work without improving required behavior.
// Contract: P-WIRE-JSON-01; the baseline exposes Query, Command, and Observation over JSON/HTTP.
func TestStandardJSONBaselineRunsQueryCommandAndObservation(t *testing.T) {
	server := httptest.NewServer(wire.NewFixtureHandler())
	defer server.Close()
	client := server.Client()

	queryResponse, err := client.Get(server.URL + "/json/query?aggregate_id=synthetic-json-aggregate")
	if err != nil {
		t.Fatal(err)
	}
	if got := queryResponse.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("JSON query content type: got %q, want application/json", got)
	}
	var query map[string]any
	if err := json.NewDecoder(queryResponse.Body).Decode(&query); err != nil {
		queryResponse.Body.Close()
		t.Fatal(err)
	}
	queryResponse.Body.Close()
	if query["aggregate_id"] != "synthetic-json-aggregate" || query["aggregate_version"] != float64(0) {
		t.Fatalf("unexpected JSON query response: %#v", query)
	}

	commandBody, err := json.Marshal(map[string]any{
		"aggregate_id":     "synthetic-json-aggregate",
		"expected_version": 0,
		"idempotency_key":  "synthetic-json-command-key",
		"action":           "acknowledge",
	})
	if err != nil {
		t.Fatal(err)
	}
	commandResponse, err := client.Post(server.URL+"/json/command", "application/json", bytes.NewReader(commandBody))
	if err != nil {
		t.Fatal(err)
	}
	if got := commandResponse.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("JSON command content type: got %q, want application/json", got)
	}
	var command map[string]any
	if err := json.NewDecoder(commandResponse.Body).Decode(&command); err != nil {
		commandResponse.Body.Close()
		t.Fatal(err)
	}
	commandResponse.Body.Close()
	if command["aggregate_version"] != float64(1) || command["duplicate"] != false {
		t.Fatalf("unexpected JSON command response: %#v", command)
	}

	observationBody := []byte(`{"id":"synthetic-json-observation","source":"/synthetic/json-consumer","type":"personal.observation.device.foreground-changed.v1","dataschema":"https://schemas.example.test/observation.v1.json"}`)
	observationResponse, err := client.Post(server.URL+"/json/observe", "application/json", bytes.NewReader(observationBody))
	if err != nil {
		t.Fatal(err)
	}
	if got := observationResponse.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("JSON observation content type: got %q, want application/json", got)
	}
	defer observationResponse.Body.Close()
	var observation map[string]any
	if err := json.NewDecoder(observationResponse.Body).Decode(&observation); err != nil {
		t.Fatal(err)
	}
	if observation["id"] != "synthetic-json-observation" {
		t.Fatalf("unexpected JSON observation response: %#v", observation)
	}
}

// Why: A lost reply after a server-side effect must not double-apply a retried command.
// Risk: Intermittent links can leave callers unsure whether a command committed.
// Contract: P-WIRE-DELIVERY-01; retries are caller-controlled and deduplicated by idempotency key.
func TestLostResponseRequiresExplicitIdempotentRetry(t *testing.T) {
	connectServer := httptest.NewServer(wire.NewFixtureHandler())
	defer connectServer.Close()
	connectHTTPClient := &http.Client{Transport: &dropFirstResponseRoundTripper{
		base:   connectServer.Client().Transport,
		target: wirev1connect.WireServiceCommandProcedure,
	}}
	connectClient := wirev1connect.NewWireServiceClient(connect.NewClient(connecthttp.NewTransport(connectHTTPClient, connectServer.URL)))
	command := &wirev1.CommandRequest{
		AggregateId:     "synthetic-connect-aggregate",
		ExpectedVersion: 0,
		IdempotencyKey:  "synthetic-connect-key",
		Action:          "acknowledge",
	}
	if _, err := connectClient.Command(context.Background(), proto.Clone(command).(*wirev1.CommandRequest)); err == nil {
		t.Fatal("first Connect response was expected to be lost")
	}
	connectRetry, err := connectClient.Command(context.Background(), proto.Clone(command).(*wirev1.CommandRequest))
	if err != nil {
		t.Fatal(err)
	}
	if !connectRetry.Duplicate || connectRetry.AggregateVersion != 1 {
		t.Fatalf("Connect retry was not deduplicated: %+v", connectRetry)
	}
	connectQuery, err := connectClient.Query(context.Background(), &wirev1.QueryRequest{AggregateId: command.AggregateId})
	if err != nil {
		t.Fatal(err)
	}
	if connectQuery.AggregateVersion != 1 {
		t.Fatalf("Connect retry applied more than once: version=%d", connectQuery.AggregateVersion)
	}

	jsonServer := httptest.NewServer(wire.NewFixtureHandler())
	defer jsonServer.Close()
	jsonHTTPClient := &http.Client{Transport: &dropFirstResponseRoundTripper{
		base:   jsonServer.Client().Transport,
		target: "/json/command",
	}}
	body, err := json.Marshal(map[string]any{
		"aggregate_id":     "synthetic-json-aggregate",
		"expected_version": 0,
		"idempotency_key":  "synthetic-json-key",
		"action":           "acknowledge",
	})
	if err != nil {
		t.Fatal(err)
	}
	postJSONCommand := func() (map[string]any, error) {
		response, err := jsonHTTPClient.Post(jsonServer.URL+"/json/command", "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		var result map[string]any
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			return nil, err
		}
		return result, nil
	}
	if _, err := postJSONCommand(); err == nil {
		t.Fatal("first JSON response was expected to be lost")
	}
	jsonRetry, err := postJSONCommand()
	if err != nil {
		t.Fatal(err)
	}
	if jsonRetry["duplicate"] != true || jsonRetry["aggregate_version"] != float64(1) {
		t.Fatalf("JSON retry was not deduplicated: %#v", jsonRetry)
	}
	queryResponse, err := jsonHTTPClient.Get(jsonServer.URL + "/json/query?aggregate_id=synthetic-json-aggregate")
	if err != nil {
		t.Fatal(err)
	}
	defer queryResponse.Body.Close()
	var jsonQuery map[string]any
	if err := json.NewDecoder(queryResponse.Body).Decode(&jsonQuery); err != nil {
		t.Fatal(err)
	}
	if jsonQuery["aggregate_version"] != float64(1) {
		t.Fatalf("JSON retry applied more than once: %#v", jsonQuery)
	}
}

// Why: A disconnected caller must receive an error instead of an empty successful result.
// Risk: Treating network unavailability as success could discard a pending Query or Command.
// Contract: P-WIRE-DELIVERY-02; neither protocol queues work while the service is offline.
func TestUnavailableServerReturnsErrors(t *testing.T) {
	server := httptest.NewServer(wire.NewFixtureHandler())
	baseURL := server.URL
	server.Close()

	connectClient := wirev1connect.NewWireServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, baseURL)))
	if _, err := connectClient.Query(context.Background(), &wirev1.QueryRequest{AggregateId: "synthetic-offline-aggregate"}); err == nil {
		t.Fatal("Connect query against a stopped server returned no error")
	}
	if response, err := http.Get(baseURL + "/json/query?aggregate_id=synthetic-offline-aggregate"); err == nil {
		response.Body.Close()
		t.Fatal("JSON query against a stopped server returned no error")
	}
}

type dropFirstResponseRoundTripper struct {
	base    http.RoundTripper
	target  string
	dropped bool
}

func (r *dropFirstResponseRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if request.URL.Path == r.target && !r.dropped {
		r.dropped = true
		_ = response.Body.Close()
		return nil, errors.New("synthetic response loss after server processing")
	}
	return response, nil
}
