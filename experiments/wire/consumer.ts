// Why: This generated TypeScript consumer must deliver exact Observation fields through Connect.
// Risk: Serialization or handler mapping could silently drop or alter trace, classification, schema, or payload data.
// Contract: P-WIRE-API-01; this manual Node smoke is separate from the Go cases.json runner.
import assert from "node:assert/strict";
import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-node";
import { Classification, WireService } from "./gen/ts/personalos/wire/v1/wire_pb.ts";

async function main() {
  const baseUrl = process.argv[2] ?? "http://127.0.0.1:18080";
  const client = createClient(
    WireService,
    createConnectTransport({ baseUrl, httpVersion: "1.1" }),
  );

  const aggregateId = "synthetic-ts-aggregate";
  const initial = await client.query({
    aggregateId,
    correlationId: "synthetic-ts-correlation",
  });
  assert.equal(initial.aggregateVersion, 0n);

  const command = await client.command({
    aggregateId,
    expectedVersion: initial.aggregateVersion,
    idempotencyKey: "synthetic-ts-command-key",
    correlationId: initial.correlationId,
    causationId: "synthetic-ts-capture",
    action: "acknowledge",
  });
  assert.equal(command.aggregateVersion, 1n);
  assert.equal(command.duplicate, false);

  const wantedObservation = {
    id: "synthetic-ts-observation",
    source: "/synthetic/typescript-consumer",
    type: "personal.observation.device.foreground-changed.v1",
    subject: "device/synthetic-7",
    time: "2026-12-07T01:00:00Z",
    correlationId: "synthetic-ts-correlation",
    causationId: "synthetic-ts-capture",
    aggregateVersion: "1",
    classification: "CLASSIFICATION_PERSONAL",
    dataschema: "https://schemas.example.test/observation.v1.json",
    data: Buffer.from('{"activity":"synthetic"}').toString("base64"),
  };
  const sentObservation = {
    id: wantedObservation.id,
    source: wantedObservation.source,
    type: wantedObservation.type,
    subject: wantedObservation.subject,
    time: wantedObservation.time,
    correlationId: initial.correlationId,
    causationId: "synthetic-ts-capture",
    aggregateVersion: command.aggregateVersion,
    classification: Classification.PERSONAL,
    dataschema: wantedObservation.dataschema,
    data: new TextEncoder().encode('{"activity":"synthetic"}'),
  };
  const observation = await client.observe({ observation: sentObservation });
  assert.equal(observation.id, "synthetic-ts-observation");
  assert.equal(observation.aggregateVersion, 1n);

  const recordedResponse = await fetch(`${baseUrl}/fixture/observations/${encodeURIComponent(wantedObservation.id)}`);
  assert.equal(recordedResponse.status, 200);
  const receivedObservation = await recordedResponse.json();
  for (const field of ["id", "source", "type", "subject", "time", "correlationId", "causationId", "aggregateVersion", "classification", "dataschema", "data"]) {
    assert.equal(receivedObservation[field], wantedObservation[field], `fixture received unexpected Observation ${field}`);
  }

  console.log(JSON.stringify({
    consumer: "generated TypeScript descriptor + Connect client",
    queryVersion: initial.aggregateVersion.toString(),
    commandVersion: command.aggregateVersion.toString(),
    observationId: observation.id,
  }));
}

void main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
