# Delivery experiments

This module measures DBOS and Watermill behavior against disposable PostgreSQL fixtures. It is not production code and does not decide whether the project adopts either library.

## Run

From the repository root, run the pinned PoC dispatcher:

```bash
bash scripts/ci/check.sh poc delivery
```

For local Go-only validation from this directory, run:

```bash
go vet ./...
go build ./...
go test -p 1 -v ./...
```

The Testcontainers cases require a working Docker daemon. `TestServiceDSNRuntimeRoleAndWatermillRoundTrip` requires the CI-only `PERSONAL_OS_TEST_DSN` runtime connection and `PERSONAL_OS_TEST_ADMIN_DSN` setup connection. Outside CI, unavailable infrastructure is reported as `ci_only` skips; with `CI=true`, missing required infrastructure fails the test. A local package pass with skipped cases is not runtime evidence.

## Cases

- `TestDBOSSleepAndStableWorkflowIDSurviveRuntimeRestart` measures sleep, a recorded step result, and replay of a completed deterministic workflow ID after DBOS runtime recreation.
- `TestDBOSEventWaitReceivesDurableSend` sends an event to a durable receiver and checks the result.
- `TestDBOSAttributeUpdateAndCancellation` checks a workflow attribute update and observes the cancelled status.
- `TestWatermillPublishRollbackDoesNotEscapeTransaction` checks that a publish performed through a PostgreSQL transaction disappears on rollback.
- `TestWatermillProcessKillBeforeAckRedelivers` kills a separate consumer process after delivery but before ACK, then checks redelivery.
- `TestWatermillKeepsPublishOrderWhenAggregateSequenceArrivesReversed` checks that Watermill preserves publish order and does not reorder by Aggregate sequence metadata.
- `TestWatermillInboxDeduplicatesRepeatedEventID` checks a synthetic Inbox primary-key guard against repeated delivery of one logical event ID.
- `TestInboxCommitBeforeDBOSStartRecoversAcrossRestart` kills a process after the Inbox transaction commits and before DBOS starts, then starts DBOS using the persisted workflow ID and checks that replay does not repeat the recorded effect.
- `TestInboxDBOSStartBeforeMarkerRecoversAcrossRestart` kills a child after DBOS checkpoints the workflow effect but before the Inbox marker update, then restarts DBOS, resends the same deterministic workflow ID, and checks that the effect remains exactly once.
- `TestServiceDSNRuntimeRoleAndWatermillRoundTrip` checks the CI runtime role's PostgreSQL attributes and a Watermill publish/subscribe/ACK round trip using separately provisioned admin and runtime DSNs.

The Inbox recovery cases cover process death after Inbox commit but before DBOS starts, and after DBOS checkpoints an effect but before the Inbox marker changes. They demonstrate a caller-managed recovery scan and stable workflow ID, not an atomic transaction spanning the Inbox and DBOS system tables. The tests do not cover every crash point inside a DBOS step, multiple-node concurrency, or production load.

## Pinned dependencies

`go.mod` pins DBOS Go SDK `v1.10.0`, Watermill `v1.5.3`, Watermill SQL `/v4` `v4.1.5`, pgx `v5.13.0`, and Testcontainers Go/Postgres module `v0.45.0`. The Testcontainers image is pinned by digest in `delivery_test.go`.
