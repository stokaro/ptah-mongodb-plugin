---
title: MongoDB commands per workflow
description: How many MongoDB commands the provider sends to inspect, plan and apply a schema and to run a backfill, measured through the ptah binary on MongoDB 8.0 and 9.0, and which counts grow with the schema or the data.
type: status
audience:
  - database-engineer
readerQuestion: "How many MongoDB commands does a Ptah workflow send, and what makes the number grow?"
goal: "Estimate the commands and round trips of a Ptah workflow on MongoDB from the size of the schema and the number of backfill batches."
sourceOfTruth:
  - integration/host_commands_e2e_test.go
  - internal/inspect/inspect.go
  - internal/backend/backfill.go
  - stokaro/ptah#4205
lastVerified: "2026-12-27"
evidence:
  - integration/host_commands_e2e_test.go
generated: false
searchAliases:
  - "MongoDB RPC count"
  - "MongoDB provider overhead"
  - "listIndexes per collection"
overlaps: []
disposition: keep
sidebar:
  order: 10
---

# MongoDB commands per workflow

Every MongoDB command a workflow sends costs at least one round trip to the
server, so on a distant server the number of commands decides how long the
workflow takes. The counts below were measured through the `ptah` binary and
the provider it starts, as a reader runs them. They are a property of the
provider and of Ptah, not of the server, so they say how a workflow scales:
which commands grow with the number of collections, which with the number of
backfill batches, and which stay fixed.

## How the counts were measured

`TestHostCommandCounts` in
[`integration/host_commands_e2e_test.go`](../integration/host_commands_e2e_test.go)
runs each workflow with a TCP proxy between the provider and the server. The
proxy reads each request, takes the command name from the first key of its
command document, and counts it. A command on one of the provider's own
collections, such as a `find` on `ptah.locks`, is counted apart from the same
command on a user collection.

The counts leave out the commands a driver sends to open, authenticate,
monitor and close a connection: `hello`, `isMaster`, `saslStart`,
`saslContinue` and `endSessions`. Their number depends on how many
connections the driver opens and on how long the workflow runs. They added
at most 20 commands to each workflow measured here.

The test asserts every count below except the lock checks, on each server it
runs against:

| Server | Topology |
| --- | --- |
| MongoDB 8.0.40 | standalone, with authentication |
| MongoDB 8.0.40 | single-node replica set |
| MongoDB 9.0.9 | standalone, with authentication |
| MongoDB 9.0.9 | single-node replica set |

The counts were equal on all four.

## Schema workflows

The fixture declares N collections, each with a `$jsonSchema` validator, a
unique index and a second index. A plan is `ptah schema apply --dry-run`, an
apply is `ptah schema apply --auto-approve`.

| Workflow | N = 10 | N = 40 | Grows with |
| --- | --- | --- | --- |
| Plan on an empty database | `buildInfo` 2, `listCollections` 1 | the same | nothing |
| Plan on a synced database | `buildInfo` 2, `listCollections` 1, `listIndexes` 10 | `listIndexes` 40, the rest the same | one `listIndexes` per collection |
| Apply on an empty database | `create` 10, `createIndexes` 20, `listCollections` 22, `buildInfo` 4, lock 3, lock checks 33 | `create` 40, `createIndexes` 80, `listCollections` 82, `buildInfo` 4, lock 3, lock checks 131 | one command per planned operation, plus one `listCollections` per operation on an existing collection |

`buildInfo` opens each session. Lock 3 is the `create`, `insert` and `delete`
on `ptah.locks` that make the lock collection, take the lock and release it.

Inspection reads the catalog in bounded batches. One `listCollections`
returns up to 500 collections, and each further 500 cost one `getMore`. One
`listIndexes` per collection returns up to 100 indexes, and each further 100
cost one `getMore`. Inspection stops at 10000 collections in a database or
1000 indexes on a collection and refuses to report a partial catalog. These
bounds are `DefaultLimits` in
[`internal/inspect/inspect.go`](../internal/inspect/inspect.go). Inspection
reads no documents.

An apply checks each operation before it sends it. An operation on an
existing collection, such as `createIndexes`, reads the collection's UUID
with one `listCollections` and sends the command with that UUID, so the
server refuses it when the collection was replaced in between.

## A backfill

The fixture migration inserts 2000 documents into one collection in one unit
and backfills a field on all of them. It ran with a batch size of 500 and of
250.

| Commands | 4 batches of 500 | 8 batches of 250 | Grows with |
| --- | --- | --- | --- |
| `find` on the collection | 5 | 9 | one per batch, and one that finds nothing |
| `update` on the collection | 4 | 8 | one per batch |
| `update` on `ptah.checkpoints` | 4 | 8 | one per batch, saving its progress |
| `insert` on the collection | 1 | 1 | one per insert unit, of up to 10000 documents |
| `aggregate` on the collection | 5 | 9 | one count per batch, checking that the batch left no document matching the filter, and one when the loop ends |
| the history in `ptah.history` | 24 | 24 | the units, not their batches |
| the unit records in `ptah.checkpoints` | 7 | 7 | the units, not their batches |
| `listCollections` | 24 | 24 | the units, not their batches |
| `buildInfo` | 5 | 5 | the sessions |
| lock checks | 13 | 17 | one per batch and unit, and one each second |

A batch of a converging backfill costs five commands: the `find` that
selects its `_id`s, the `update` that changes them, the count that checks
none of them still matches the filter, the `update` that saves its progress,
and the lock check before it. A batch moves at most `batchSize` documents, at most 10000, so a
backfill's commands grow with the number of documents divided by the batch
size and never hold more than one batch in one command.

Ptah writes the history before each unit and after the last one. The write
before a unit also records that the unit before it is done. These counts are
those of Ptah v0.47.2.

Lock checks are a `find` on `ptah.locks`. The provider checks the lock before
each unit, each batch and each history write, and Ptah checks it once a
second while a run holds it. So their number depends on how long the run
takes, and the test logs it without asserting it.

## Time

The measurement ran the client on a Mac and the servers in Docker on a Linux
host, over a link with a 28 ms round trip. Each command costs at least one
round trip, so the time of a workflow follows its command count: the plan of
the synced 40-collection database took 1.8 seconds for 55 commands, and its
apply 11 seconds for 358. On a link with a shorter round trip, each command
costs less in proportion.

## Re-verify

Run the test against a server of your own, with the variables the
[README](../README.md#build-and-test) lists and a `ptah` binary in
`PTAH_HOST_TEST_BIN`:

```console
sh scripts/run-live-tests.sh -run '^TestHostCommandCounts$' -v
```

The log of each workflow lists every command, the connection commands and
the lock checks included, and the time it took.
