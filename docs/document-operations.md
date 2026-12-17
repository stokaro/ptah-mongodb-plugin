---
title: MongoDB document operations
description: The units a mongodb.json migration file takes to read and write documents, insert, update, delete, assert and backfill, every field they take, the bounds on a write of many documents, preconditions, checkpoints and how a backfill resumes.
type: reference
audience:
  - database-engineer
  - ci-operator
readerQuestion: "Which document operations can a MongoDB migration file run, which fields does each take, and what does each leave when it stops?"
goal: "Write document operations the provider accepts, that state their bounds, and that a rerun after a failure does not apply twice."
sourceOfTruth:
  - internal/docop
  - internal/migration
  - internal/backend/operations.go
  - internal/backend/backfill.go
  - internal/connect/writes.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB backfill"
  - "MongoDB data migration"
  - "expectedAtMost"
  - "ptah.checkpoints"
overlaps: []
disposition: keep
sidebar:
  order: 4
---

# MongoDB document operations

A document operation is a unit of a `mongodb.json` migration file that reads
or writes documents: `insert`, `update`, `delete`, `assert` or `backfill`.
Ptah never generates one, because a schema difference says nothing about how
documents should change. You write them, in a file of their own or beside the
units `ptah migrations generate` writes.
[Migrations on MongoDB](migrations.md) describes the file format, how a run
proceeds and what each outcome means for a rerun.

## An example file

This file checks a precondition, inserts two documents, updates the users that
have no plan, backfills a derived field in batches, deletes expired sessions
and checks the result:

<!-- example: 1767225600_plans.up.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "assert", "collection": "users", "filter": {"status": "legacy"}, "expect": "absent"},
    {"op": "insert", "collection": "plans", "documents": [
      {"_id": "free", "seats": {"$numberInt": "1"}},
      {"_id": "team", "seats": {"$numberInt": "10"}}
    ]},
    {"op": "update", "collection": "users", "filter": {"plan": {"$exists": false}},
      "update": {"$set": {"plan": "free"}}, "multi": true, "expectedAtMost": {"$numberLong": "5000"}},
    {"op": "backfill", "collection": "users", "minServerVersion": "8.0",
      "filter": {"emailLower": {"$exists": false}},
      "update": [{"$set": {"emailLower": {"$toLower": "$email"}}}],
      "batchSize": {"$numberInt": "1000"}, "timeBudget": "10m", "converges": true},
    {"op": "delete", "collection": "sessions",
      "filter": {"expiresAt": {"$lt": {"$date": {"$numberLong": "1767225600000"}}}}, "multi": true,
      "expectedAtMost": {"$numberLong": "100000"}, "maxTime": "2m"},
    {"op": "assert", "collection": "plans", "filter": {}, "count": {"$numberLong": "2"}}
  ]
}
```

Every number names its BSON type, as
[the migration file](migrations.md#the-migration-file) requires.

## Operations

Every operation names its `collection` in the target database. No operation
may name a collection MongoDB owns or one of the provider's own collections.

| `op` | Fields | Runs |
| --- | --- | --- |
| `insert` | `documents`, from 1 to 10000; `bypassDocumentValidation` | one ordered `insert` |
| `update` | `filter`, `update`, `multi`, `expectedAtMost`, `maxTime`, `bypassDocumentValidation` | `update` of the first match, or of every match with `multi: true` |
| `delete` | `filter`, `multi`, `expectedAtMost`, `maxTime` | `delete` of the first match, or of every match with `multi: true` |
| `assert` | `filter`, and `count` or `expect` (`exists` or `absent`) | a count of the matches, no further than the expectation needs |
| `backfill` | `filter`, `update`, `batchSize` from 1 to 10000, `timeBudget`, `converges`, `bypassDocumentValidation` | batches of `update` in `_id` order; see [Backfills](#backfills) |

An `update` is a document of update operators, such as `{"$set": ...}`, or an
update pipeline of `$addFields`, `$set`, `$project`, `$unset`, `$replaceRoot`
and `$replaceWith` stages. A document without operators would replace each
match and is refused. A `count` is `$numberInt` or `$numberLong`. A
`timeBudget` is a duration such as `"10m"`, in whole milliseconds.

No operation runs code or a command the author names. There is no
`runCommand`, and a filter, update or pipeline that holds `$where`,
`$function`, `$accumulator`, a JavaScript value, `$out` or `$merge` is refused.
`bypassDocumentValidation: true` skips the collection's validator, and only
where the unit writes it.

Each operation states what it may write, and what a stop leaves:

| `op` | Writes at most | A stop leaves |
| --- | --- | --- |
| `insert` | the documents it lists | nothing when the server refuses the first document, and `NOT_APPLIED`; the documents before the refused one when it refuses a later one, and `UNKNOWN` |
| `update`, `delete` | one document; with `multi: true`, the documents the filter matches, which the unit bounds with `expectedAtMost` | nothing when the unit is refused before the write; with `multi: true`, any of the matches once the write was sent, and `UNKNOWN` |
| `assert` | nothing | nothing; an assertion that does not hold stops the migration as `NOT_APPLIED` |
| `backfill` | the documents the filter matches, in batches | the batches done so far; see [Backfills](#backfills) |

## Writes of many documents

MongoDB applies an `update` or a `delete` with `multi: true` to each matching
document on its own, not to the set as a whole, so a write that fails part of
the way keeps the documents it changed. Such a unit states `expectedAtMost`,
the most documents its filter may match, as `$numberInt` or `$numberLong` from
1. A unit without `multi` writes one document and takes no bound.

Before the write, the provider counts the matches, no further than one past
the bound. When there are more, the unit is `NOT_APPLIED` and nothing is
written. The count does not stop a concurrent writer: a document that comes to
match the filter between the count and the write is written too. When the
write matched more documents than the bound, the outcome is still applied, and
its reason gives the count, the bound and the cause. Where that matters, narrow
the filter or run the migration while nothing else writes the collection.

`maxTime` limits how long the server runs each command of an `update` or a
`delete`, the count and the write. It is a duration such as `"30s"`, in whole
milliseconds, from 1 millisecond to 24 hours, and the provider sends the time
left as `maxTimeMS`. A count the limit stops changed nothing, and the unit is
`NOT_APPLIED`. A write the limit stops is `UNKNOWN`, because the server may
have written documents before it stopped. An `insert` takes no `maxTime`.

## Preconditions

Every document operation also takes preconditions, checked each time the unit
runs:

| Field | Holds when |
| --- | --- |
| `collectionUUID` | the collection's UUID equals this binary value of subtype 4, so a unit written for one collection never runs on a collection dropped and created again under its name |
| `minServerVersion` | the server's version is at least this `major.minor` or `major.minor.patch` |
| `minFeatureCompatibilityVersion` | the feature compatibility version is at least this one |

A unit whose collection does not exist, or is a view, does not run: a document
operation never creates a collection. A backfill on a time-series collection is
refused, because it has no `_id` index to walk. An `assert` that does not hold
stops the migration with nothing changed.

## Checkpoints

Before it sends an `insert`, `update`, `delete` or `backfill`, the provider
writes a record of the unit to `ptah.checkpoints`, keyed by the unit's change
ID and the SHA-256 of its payload. It deletes the record once the outcome is
confirmed. A record that outlives its run marks a unit whose effect is
unknown, and a rerun of that unit is refused with a reason that asks for the
recovery. Schema operations leave no record: the UUID and definition checks
stand in for one.
[Recover a unit with an unknown outcome](usage.md#recover-a-unit-with-an-unknown-outcome)
gives the steps.

## Backfills

A backfill selects up to `batchSize` `_id`s that match `filter`, in `_id`
order after the last `_id` it handled. It updates the documents among them
that still match `filter`, and saves the last `_id` in its record. It repeats
until a batch selects nothing. Between batches it stops at its `timeBudget`,
when the call ends, or when the session lost its lock. Without a
`timeBudget`, only the end of the call or a lost lock stops it early. A stop
before the first batch changed nothing and is `NOT_APPLIED`. A later stop
keeps the work done so far, and the outcome is `UNKNOWN`.

Write a backfill so that a rerun is harmless:

- Declare `converges: true` only when the update makes each document stop
  matching the filter, as setting a field the filter requires to be missing
  does. A converging backfill needs a non-empty filter.
- A converging backfill resumes after the saved `_id` when it runs again. When
  its loop ends, it counts the documents the filter still matches. If any
  match, such as a document inserted behind the loop, the outcome is
  `UNKNOWN`, and the next run sweeps again from the first `_id`.
- After each batch, a converging backfill checks that the filter matches none
  of the batch's documents. When one still matches, `converges` is false, as
  `$inc` on a filter of `{"active": true}` makes it, and a resumed run would
  apply the update to those documents again. The run stops as `UNKNOWN` with a
  reason that names the backfill, and its record stays, marked as not
  resumable. A rerun is refused until you check the documents, correct the
  unit and delete the record.
- A backfill without `converges` runs once. If it stops part of the way, a
  rerun is refused until an operator checks the documents and deletes its
  record.

A backfill is how an expand and contract change moves data. Add the new field
or the looser validator first, deploy writers that fill it, backfill the old
documents, check the result with an `assert`, and tighten the validator in a
later migration.
