---
title: Migrations on MongoDB
description: How the MongoDB provider plans schema operations, the mongodb.json migration file and its document operations, what NOT_APPLIED, PARTIAL and UNKNOWN mean for a rerun, how a backfill resumes, and what a down migration can restore.
type: concept
sourceMode: source-neutral
audience:
  - database-engineer
  - ci-operator
readerQuestion: "How does a migration run on MongoDB, what does a mongodb.json file hold, and what does a failure leave behind?"
goal: "Write, generate and run MongoDB migration files, and predict what a stopped run leaves and how it resumes."
sourceOfTruth:
  - internal/plan
  - internal/model/operation.go
  - internal/apply
  - internal/migration
  - internal/docop
  - internal/backend/execute.go
  - internal/backend/operations.go
  - internal/backend/backfill.go
  - internal/backend/history.go
  - internal/backend/transactions.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "mongodb.json"
  - "MongoDB backfill"
  - "MongoDB migration file"
  - "MongoDB down migration"
overlaps: []
disposition: keep
sidebar:
  order: 3
---

# Migrations on MongoDB

A MongoDB change runs as MongoDB commands, one command per unit, outside any
transaction. `ptah schema apply` runs the units a plan renders, and
`ptah migrations up` and `down` run the units of a migration file. Both go
through one executor, so they share the refusals and the outcomes on this page.
Ptah's [apply reference](https://docs.ptah.run/edge/versioned/apply/)
describes a migration run for every engine; this page says what is particular
to MongoDB.

## Planned operations

A plan turns each change into typed operations. Each operation is one MongoDB
command, and the provider checks the object it names before it sends it:

| Operation | Command | Checked before it is sent |
| --- | --- | --- |
| `createCollection`, `createView` | `create` | nothing; the server refuses a name that exists |
| `modifyCollection` | `collMod` | the collection exists with the options the operation expects |
| `dropCollection` | `drop` | the collection exists with the options the operation expects |
| `createIndex` | `createIndexes` | the collection exists |
| `modifyIndex` | `collMod` with `index` | the index exists with the specification the operation expects |
| `dropIndex` | `dropIndexes` | the index exists with the specification the operation expects |
| `modifyView` | `collMod` with `viewOn` and `pipeline` | the view exists with the definition the operation expects |
| `dropView` | `drop` | the view exists with the definition the operation expects |

An operation of a plan also expects the UUID of each collection the plan
read. `ptah schema apply`, and a saved plan applied later, never run a unit on
a collection that was dropped and created again under the same name, even
with the same definition. A command on an existing collection carries a UUID
as `collectionUUID`: the plan's, or the one the provider read just before the
command, so the server refuses the command when the collection is replaced
between the check and the command.

A change in several steps expects, at each step, the definition the steps
before it leave, as the server reports it. When a check fails, the unit is
`NOT_APPLIED`, and the reason names the fields that differ, never their
values.

There is no raw command: an operation validates its own body, so a unit
cannot carry a command the planner would not write.

The plan orders the operations by their dependencies:

- `collMod` changes a validator, its level and action, the pre- and post-image
  setting, a capped collection's size and max, and an index's TTL and hidden
  flag in place.
- An index whose key pattern or another fixed option changes is replaced:
  dropped, then created again, so for a moment the collection has neither. A
  rename is a drop and a create. On one collection, an index is dropped before
  another of the same key pattern is created, because the server refuses two
  that differ only by name.
- A unique conversion is two steps, `prepareUnique` and then `unique`. When
  documents share a key, the second step fails; the index stays prepared and
  refuses new duplicates until they are resolved.
- The 9.0 `constraint` level is reached only from `strict` after
  `prepareConstraintValidationLevel`, and under it the validator cannot
  change. Changing its validator takes four steps: lower to `strict`, change
  the validator, prepare, restore `constraint`. Enforcement is weaker until
  the last step runs, so the first step is destructive.
- A collection is dropped only when Ptah's plan policy approves a destructive
  change, and never while a declared view reads it.

Each operation carries an effect in Ptah's vocabulary:

| Effect | Operations |
| --- | --- |
| Destructive | dropping a collection; creating a TTL index or shortening a TTL; lowering a capped limit; lowering the constraint level |
| Behavioral | creating a unique index; a validation change or the constraint preparation; the pre- and post-image setting; hiding an index or converting it to unique; dropping an index or a view; changing a view |
| Additive | creating a collection, a view or a plain index; raising a capped limit |

A TTL is destructive because expiry deletes documents, and restoring the
earlier TTL does not bring them back.

## The migration file

A migration file of this provider ends in `.mongodb.json`, as in
`1767225600_plans.up.mongodb.json`. Ptah hashes it byte for byte in `ptah.sum`,
like any migration file, and the provider splits it into units. The file is
one document of canonical Extended JSON v2 with three fields:

- `formatVersion`, which is `{"$numberInt": "1"}`;
- `provider`, this provider's ID;
- `units`, the units in the order they run.

Each unit is a document whose `op` names what it does. This file checks a
precondition, inserts two documents, updates the users that have no plan,
backfills a derived field in batches, deletes expired sessions and checks the
result:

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

Every number names its type and a date is `{"$date": {"$numberLong":
"..."}}`. Relaxed Extended JSON, such as a bare `1` or an ISO date string, is
refused, because it does not say which BSON type the author meant;
[Declaring MongoDB objects](declarations.md) gives the full rules. A key that
repeats in one document, a field the format does not define, an unknown `op`
and another `formatVersion` are refused too, and so is a file over 64 MiB. A
refusal names the byte range of the unit at fault. Whitespace between tokens
is free in a file you write.

## Document operations

A document operation is a unit an author writes. Every one names its
`collection` in the target database, and no operation may name a collection
MongoDB owns or one of the provider's own collections.

| `op` | Fields | Runs |
| --- | --- | --- |
| `insert` | `documents`, from 1 to 10000; `bypassDocumentValidation` | one ordered `insert` |
| `update` | `filter`, `update`, `multi`; `bypassDocumentValidation` | `update` of the first match, or of every match with `multi: true` |
| `delete` | `filter`, `multi` | `delete` of the first match, or of every match with `multi: true` |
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

### Preconditions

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

## Generate a migration

`ptah migrations generate` compares the schema with the database and writes
the plan as a pair of files in this format:

```console
ptah migrations generate --schema-file schema.hcl --db-url mongodb://localhost:27017/app --migrations-dir migrations --name add_users
```

```text
migrations/1797502368_add_users.up.mongodb.json
migrations/1797502368_add_users.down.mongodb.json
```

The engine declares one format, so no flag selects it. Each planned operation
is one `native` unit on a line of its own: the operation's value as the plan
carried it, with its kind, schema version, owner, definition digest and BSON
payload. The same plan gives the same bytes every time:

```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op":"native","kind":"ptah.run/mongodb/collection","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","kind":"ptah.run/mongodb/collection","name":"users"},"definitionSha256":"43e00bd6ac376fb17a9daa8058517b6314f3091296f7561423f4feb14b3bf94d","payload":{"op":"createCollection","collection":"users","body":{"validator":{"email":{"$type":"string"}}}}},
    {"op":"native","kind":"ptah.run/mongodb/index","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","path":["users"],"kind":"ptah.run/mongodb/index","name":"email_1"},"definitionSha256":"df63ad39c378e560c1b0abbdd52092f3a3ccce30a8d898cd0cf6275ac30fbfa6","payload":{"op":"createIndex","collection":"users","index":"email_1","body":{"key":{"email":{"$numberInt":"1"}},"name":"email_1","unique":true}}}
  ]
}
```

A `native` unit runs as the operation would from a plan, with one
difference: it expects no collection UUID. A file applies to any database at
the version it was generated for, not only to the one Ptah read, and a
collection has another UUID in every database. A unit of a file expects each
object by name and by definition instead: a change or a drop expects the
collection's options, the index's specification or the view's definition the
plan read, and a creation expects the name to be free, which the server
checks. On a database that has drifted from the version the file expects, the
first unit that finds another definition is `NOT_APPLIED`, and nothing after
it runs. The command still carries the UUID the provider read just before
it.

When Ptah writes a migration file, it asks the provider for the file's units
in the file form, and the provider renders each operation without the UUID.
An operation that would then check nothing is refused by name, and Ptah
writes no file. The provider writes each unit as Ptah hands it over, and only
when the unit reads back unchanged. A unit that still expects a UUID, such as
one Ptah rendered for `ptah schema apply`, is refused by name rather than
written without it. A document operation is never generated: a schema difference says
nothing about how documents should change, so you write those units yourself,
in the same file or in one of their own. After you edit a file, rewrite
`ptah.sum` with `ptah migrations hash`.

The generate options that read or rewrite SQL statements are refused with a
file of this format: `--check-destructive`, `--report`, `--shadow-db` and
`--qualifier`.

## Run migrations

`ptah migrations up` runs the pending files in version order. Each run needs
`--allow-destructive`:

```console
ptah migrations up --db-url mongodb://localhost:27017/app --migrations-dir migrations --allow-destructive
```

Without the flag, Ptah's data-safety gate stops the run before anything is
sent. The gate reads SQL statements, and a file of this format holds MongoDB
operations, so the gate cannot tell whether a pending migration destroys data.
It refuses the file by name rather than let it through unjudged:

```text
the data-safety gate reads SQL migrations and cannot judge a migration of a native format: migrations/1797502368_add_users.up.mongodb.json (format "mongodb.json"); review them and rerun with --allow-destructive
```

Review each pending file, its drops, TTLs, deletes and updates, before you
pass the flag. `ptah migrations lint` reads SQL too, and refuses an engine with
no SQL by name.

Before the first unit, Ptah prepares the history and takes the migration lock,
both in the target database; [Using the MongoDB provider with Ptah](usage.md)
describes them. A session that lost its lock runs no further unit.

## Outcomes and what a rerun does

Ptah records a migration as in flight, runs its units, then records it as
applied. What the provider reports for a unit decides what happens next:

| Outcome | Means | Before the unit runs again |
| --- | --- | --- |
| applied | the server confirmed the command or the write | nothing; the unit is done |
| `NOT_APPLIED` | the first unit changed nothing: a precondition or an assertion does not hold, or the server refused the command | fix the cause; nothing needs undoing |
| `PARTIAL` | the units before the stopping one were applied, and the stopping one changed nothing | fix the cause; the applied units stay applied and need not run again |
| `UNKNOWN` | the unit may have changed something | inspect what it changed; a document operation is refused while its record is in `ptah.checkpoints`, except a converging backfill, which resumes |

A refusal proves nothing changed when the server refused a schema command, a
write of one document, or an insert before its first document. A unit is
`UNKNOWN` when the connection broke after the command left, the call timed
out or was canceled, the server reported a write concern error, or a write of
many documents failed part of the way. MongoDB reports such an update as
having changed no document when it changed some: on 8.0.40 and 9.0.9, a
`multi` update that fails validation on the 51st document reports
`nModified: 0` and leaves 50 documents changed. So the provider never reports
it as `NOT_APPLIED`. A canceled call closes the connection, and the server can
finish an index build anyway.

[Recover a unit with an unknown outcome](usage.md#recover-a-unit-with-an-unknown-outcome)
gives the steps. Ptah's
[Repair a dirty revision state](https://docs.ptah.run/edge/versioned/maintain-history/#repair-a-dirty-revision-state)
says how to resume a migration that stopped part of the way, or record it once
you finished it by hand.

## Checkpoints

Before it sends an `insert`, `update`, `delete` or `backfill`, the provider
writes a record of the unit to `ptah.checkpoints`, keyed by the unit's change
ID and the SHA-256 of its payload. It deletes the record once the outcome is
confirmed. A record that outlives its run marks a unit whose effect is
unknown, and a rerun of that unit is refused with a reason that asks for the
recovery. Schema operations leave no record: the UUID and definition checks
stand in for one.

## Backfills

A backfill selects up to `batchSize` `_id`s that match `filter`, in `_id`
order after the last `_id` it handled. It updates the documents among them
that still match `filter`, and saves the last `_id` in its record. It repeats
until a batch selects nothing. Between batches it stops at its `timeBudget`,
when the call ends, or when the session lost its lock. Without a
`timeBudget`, only the end of the call or a lost lock stops it early. A stop
before the first batch
changed nothing and is `NOT_APPLIED`. A later stop keeps the work done so far,
and the outcome is `UNKNOWN`.

Write a backfill so that a rerun is harmless:

- Declare `converges: true` only when the update makes each document stop
  matching the filter, as setting a field the filter requires to be missing
  does. A converging backfill needs a non-empty filter.
- A converging backfill resumes after the saved `_id` when it runs again. When
  its loop ends, it counts the documents the filter still matches. If any
  match, such as a document inserted behind the loop, the outcome is
  `UNKNOWN`, and the next run sweeps again from the first `_id`.
- A backfill without `converges` runs once. If it stops part of the way, a
  rerun is refused until an operator checks the documents and deletes its
  record.

A backfill is how an expand and contract change moves data. Add the new field
or the looser validator first, deploy writers that fill it, backfill the old
documents, check the result with an `assert`, and tighten the validator in a
later migration.

## Down migrations

A generated down file holds the reverse of each change of the up file,
planned against the state the up file leaves:

- What the up file created is dropped. The drop expects the definition the
  creation produced.
- What the up file dropped is created again from its definition. A collection
  comes back with its indexes.
- A change from one definition to another changes it back: a validator and
  its level and action, a capped limit, a TTL, a hidden flag, a unique index
  or a view's pipeline. The reverse takes the steps the forward rules require,
  so on 9.0 a collection leaves the `constraint` level, or reaches it again,
  through the same steps a plan takes. An index that `collMod` cannot change
  back, such as one made unique, is dropped and created again.

Each reverse change carries the effect a forward change of its kind carries,
so restoring a dropped TTL index, or a lower capped limit, is destructive.
The units of a down file expect objects by name and definition, as the up
file's do.

A down file restores definitions, never data, and Ptah prints a note for each
change whose reverse cannot restore what the forward change removed:

- a collection the up file dropped comes back empty;
- documents a TTL expired, or a capped collection removed, stay gone;
- a value an `update` or a backfill overwrote is not captured anywhere;
- documents a `delete` removed are not captured anywhere;
- state only the server writes, such as an index's `prepareUnique` flag that
  the up file cleared, stays cleared;
- the indexes of a dropped time-series collection, which the provider does not
  model, are not created again.

A down file for a migration you wrote holds the compensating units you write,
such as a `delete` of the documents an `insert` added. Ptah does not derive
them. Plan a down migration as another change, not as a rollback.

## History

The history is the `ptah.history` collection, with one document for each
history table Ptah names:

```json
{"_id": "schema_migrations", "version": {"$numberLong": "3"}, "revisions": [
  {"version": "1767225600", "description": "plans", "state": "APPLIED", "direction": "UP",
   "applied": {"$numberLong": "6"}, "total": {"$numberLong": "6"}, "error": "", "errorStatement": "",
   "executionNanoseconds": {"$numberLong": "41000000"}, "checksum": "...",
   "appliedAt": {"seconds": {"$numberLong": "1767225600"}, "nanos": {"$numberInt": "0"}},
   "operatorVersion": "..."}
]}
```

Every write is one update of that document, so it is atomic on a standalone
server and on a replica set, and raises `version` by one. A write of one
revision applies only while that revision is stored as Ptah read it, or, for a
new revision, while none of its version is stored, so writers of other
revisions never make it fail. A Ptah transaction over the history replaces the
document at commit only while `version` is still the value it read. A commit
that finds the history changed writes nothing and reports the transaction
rolled back, so Ptah can retry it. This is not a MongoDB transaction, and it
covers the history alone: the units of a migration are never in it.

The history uses Ptah's own revision format. The Atlas revision format is
refused, and so is a history in a schema, which MongoDB does not have.
