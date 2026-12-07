package wire

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	wirev1 "github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v1"
	"github.com/AkatukiSora/personal-os/experiments/wire/gen/go/personalos/wire/v1/wirev1connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type fixtureService struct {
	mu           sync.Mutex
	versions     map[string]uint64
	commands     map[string]uint64
	observations map[string]*wirev1.Observation
}

// NewFixtureHandler exposes the generated Connect API and a standard JSON baseline on one local fixture.
func NewFixtureHandler() http.Handler {
	service := &fixtureService{
		versions:     make(map[string]uint64),
		commands:     make(map[string]uint64),
		observations: make(map[string]*wirev1.Observation),
	}
	server := connect.NewServer()
	wirev1connect.RegisterWireServiceHandler(server, service)

	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	mux.HandleFunc("GET /json/query", service.jsonQuery)
	mux.HandleFunc("POST /json/command", service.jsonCommand)
	mux.HandleFunc("POST /json/observe", service.jsonObserve)
	mux.HandleFunc("GET /fixture/observations/{id}", service.recordedObservation)
	return mux
}

func (s *fixtureService) Query(_ context.Context, request *wirev1.QueryRequest) (*wirev1.QueryResponse, error) {
	return &wirev1.QueryResponse{
		AggregateId:      request.AggregateId,
		AggregateVersion: s.queryVersion(request.AggregateId),
		CorrelationId:    request.CorrelationId,
	}, nil
}

func (s *fixtureService) Command(_ context.Context, request *wirev1.CommandRequest) (*wirev1.CommandResponse, error) {
	version, duplicate, err := s.applyCommand(request.AggregateId, request.ExpectedVersion, request.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	return &wirev1.CommandResponse{AggregateVersion: version, Duplicate: duplicate}, nil
}

func (s *fixtureService) Observe(_ context.Context, request *wirev1.ObserveRequest) (*wirev1.ObserveResponse, error) {
	observation := request.Observation
	if observation == nil || observation.Id == "" || observation.Source == "" || observation.Type == "" || observation.Dataschema == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "observation identity and dataschema are required")
	}
	s.mu.Lock()
	s.observations[observation.Id] = proto.Clone(observation).(*wirev1.Observation)
	s.mu.Unlock()
	return &wirev1.ObserveResponse{Id: observation.Id, AggregateVersion: observation.AggregateVersion}, nil
}

func (s *fixtureService) recordedObservation(writer http.ResponseWriter, request *http.Request) {
	s.mu.Lock()
	observation := s.observations[request.PathValue("id")]
	if observation != nil {
		observation = proto.Clone(observation).(*wirev1.Observation)
	}
	s.mu.Unlock()
	if observation == nil {
		http.NotFound(writer, request)
		return
	}

	encoded, err := protojson.Marshal(observation)
	if err != nil {
		http.Error(writer, "could not encode recorded observation", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	_, _ = writer.Write(encoded)
}

func (s *fixtureService) jsonQuery(writer http.ResponseWriter, request *http.Request) {
	aggregateID := request.URL.Query().Get("aggregate_id")
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]any{
		"aggregate_id":      aggregateID,
		"aggregate_version": s.queryVersion(aggregateID),
	})
}

func (s *fixtureService) jsonCommand(writer http.ResponseWriter, request *http.Request) {
	var command struct {
		AggregateID     string `json:"aggregate_id"`
		ExpectedVersion uint64 `json:"expected_version"`
		IdempotencyKey  string `json:"idempotency_key"`
		Action          string `json:"action"`
	}
	if err := json.NewDecoder(request.Body).Decode(&command); err != nil {
		http.Error(writer, "invalid JSON command", http.StatusBadRequest)
		return
	}
	version, duplicate, err := s.applyCommand(command.AggregateID, command.ExpectedVersion, command.IdempotencyKey)
	if err != nil {
		status := http.StatusPreconditionFailed
		if connect.CodeOf(err) == connect.CodeInvalidArgument {
			status = http.StatusBadRequest
		}
		http.Error(writer, "command precondition failed", status)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]any{"aggregate_version": version, "duplicate": duplicate})
}

func (s *fixtureService) jsonObserve(writer http.ResponseWriter, request *http.Request) {
	var observation struct {
		ID         string `json:"id"`
		Source     string `json:"source"`
		Type       string `json:"type"`
		DataSchema string `json:"dataschema"`
	}
	if err := json.NewDecoder(request.Body).Decode(&observation); err != nil {
		http.Error(writer, "invalid JSON observation", http.StatusBadRequest)
		return
	}
	if observation.ID == "" || observation.Source == "" || observation.Type == "" || observation.DataSchema == "" {
		http.Error(writer, "observation identity and dataschema are required", http.StatusBadRequest)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]any{"id": observation.ID})
}

func (s *fixtureService) queryVersion(aggregateID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.versions[aggregateID]
}

func (s *fixtureService) applyCommand(aggregateID string, expectedVersion uint64, idempotencyKey string) (uint64, bool, error) {
	if aggregateID == "" || idempotencyKey == "" {
		return 0, false, connect.NewError(connect.CodeInvalidArgument, "aggregate_id and idempotency_key are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := aggregateID + "\x00" + idempotencyKey
	if version, exists := s.commands[key]; exists {
		return version, true, nil
	}
	if expectedVersion != s.versions[aggregateID] {
		return 0, false, connect.NewError(connect.CodeFailedPrecondition, "aggregate version does not match expected_version")
	}
	version := expectedVersion + 1
	s.versions[aggregateID] = version
	s.commands[key] = version
	return version, false, nil
}
