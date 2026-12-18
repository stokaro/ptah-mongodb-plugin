---
title: Recover a stopped MongoDB migration
description: What happens when a MongoDB migration unit stops with an unknown outcome, how to read the checkpoint and the history it leaves, and how to finish the change and record it with ptah migrations repair.
type: how-to
sourceMode: source-neutral
audience:
  - database-engineer
readerQuestion: "A MongoDB migration stopped with an UNKNOWN outcome. How do I find out what it changed and finish it?"
goal: "Read the checkpoint and history a stopped unit leaves, decide what it changed, finish the change, and record the migration applied."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/apply
  - internal/backend/operations.go
  - internal/backend/history.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB UNKNOWN outcome"
  - "ptah.checkpoints"
  - "ptah.history"
  - "ptah migrations repair MongoDB"
  - "MongoDB migration transaction"
overlaps: []
disposition: keep
sidebar:
  order: 8
---

# Recover a stopped MongoDB migration

MongoDB has no transaction around a migration. The provider runs each unit as
its own command, outside any transaction, and a unit that writes many
documents is atomic per document only. When such a unit fails part of the
way, some documents changed and the provider cannot prove which. It reports
the unit `UNKNOWN`, keeps a record of it, and never runs it again on its own.
This page causes one such stop on purpose and recovers from it. CI runs every
command and file on this page.

## Prerequisites

- The provider is installed:

  <!-- guide: install -->
  ```console
  ptah providers install mongodb
  ```

- `MONGODB_URL` names a scratch database, and its login may change
  collections and write documents there.

## Starting state

An `accounts` collection whose validator caps a balance at 100. Save
`schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "accounts" {
  validator = <<-EOT
    {"balance": {"$lte": {"$numberInt": "100"}}}
  EOT
}
```

Apply it and insert four accounts in `mongosh`:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

<!-- guide: mongosh -->
```javascript
db.accounts.insertMany([
  {_id: 1, balance: 10},
  {_id: 2, balance: 20},
  {_id: 3, balance: 95},
  {_id: 4, balance: 30}
]).acknowledged
```

## A unit that stops part of the way

This migration gives every account a bonus of 10. Account 3 would go past the
cap, so the validator refuses that document. An update of many documents
states `expectedAtMost`, the most documents its filter may match: the provider
counts the matches first and writes nothing when there are more. Save
`migrations/1767225600_bonus.up.mongodb.json`:

<!-- guide: file migrations/1767225600_bonus.up.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "update", "collection": "accounts", "filter": {},
      "update": {"$inc": {"balance": {"$numberInt": "10"}}}, "multi": true,
      "expectedAtMost": {"$numberLong": "10"}}
  ]
}
```

And its down file, `migrations/1767225600_bonus.down.mongodb.json`:

<!-- guide: file migrations/1767225600_bonus.down.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "update", "collection": "accounts", "filter": {},
      "update": {"$inc": {"balance": {"$numberInt": "-10"}}}, "multi": true,
      "expectedAtMost": {"$numberLong": "10"}}
  ]
}
```

Run it:

<!-- guide: run -->
```console exits=2
ptah migrations hash --dir migrations
ptah migrations up --db-url "$MONGODB_URL" --migrations-dir migrations --allow-destructive
```

Expected output on standard error:

<!-- guide: stderr -->
```text
error: error running migrations: failed to apply migration 1767225600:
failed to execute migration unit: provider execution failed (0 of 1 units confirmed):
operation outcome is unknown: provider execution: UNKNOWN (0 units confirmed applied):
the write has no confirmed outcome: the server stopped a write of several documents part of the way:
a document failed the collection's validation; its record stays in ptah.checkpoints,
and a rerun is refused until an operator checks what it changed and deletes the record
```

MongoDB applies an update of many documents one document at a time. It
changed the accounts before account 3, refused account 3, and reported the
error. It does not say how many documents changed, so neither can the
provider.

## Read what the run left

Ptah recorded the migration as started and not finished:

<!-- guide: run -->
```console
ptah migrations status --db-url "$MONGODB_URL" --migrations-dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Dirty migration state detected
Dirty Migration: version=1767225600 state=pending direction=up applied=0/1
Error: the provider cannot tell whether the unit took effect:
run 'ptah migrations repair --version 1767225600 --resume-from 1'
```

Ptah suggests resuming from the stopped unit. Do not do that yet: a resumed
unit runs from its start, and this one adds to a value.

The provider kept the unit's record in `ptah.checkpoints`. Its `_id` is the
unit's change ID and the SHA-256 of its payload, and it names the operation
and the collection:

<!-- guide: mongosh -->
```javascript
db.getCollection("ptah.checkpoints").find().toArray().map(r => r.op + " " + r.collection).join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
update accounts
```

While the record exists, a rerun of the unit is refused, so an update that
adds to a value is never applied twice by accident.

## Decide what changed

Read the documents the unit names:

<!-- guide: mongosh -->
```javascript
db.accounts.find().sort({_id: 1}).toArray().map(a => a._id + ":" + a.balance).join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
1:20,2:30,3:95,4:30
```

Accounts 1 and 2 have the bonus; accounts 3 and 4 do not. What happens next
is a business decision. Here the bonus stands, and account 3 is raised to the
cap. Finish the change by hand:

<!-- guide: mongosh -->
```javascript
db.accounts.updateOne({_id: 3}, {$set: {balance: 100}}).modifiedCount +
  db.accounts.updateOne({_id: 4}, {$inc: {balance: 10}}).modifiedCount
```

Expected output on standard output:

<!-- guide: stdout -->
```text
2
```

## Record the outcome

Delete the unit's record:

<!-- guide: mongosh -->
```javascript
const record = db.getCollection("ptah.checkpoints").findOne({collection: "accounts"})
db.getCollection("ptah.checkpoints").deleteOne({_id: record._id}).deletedCount
```

Expected output on standard output:

<!-- guide: stdout -->
```text
1
```

Then tell Ptah that the migration is applied, without running it again:

<!-- guide: run -->
```console
ptah migrations repair --db-url "$MONGODB_URL" --migrations-dir migrations --version 1767225600 --force
```

`--resume-from` runs the units from the one you name instead, for when the
right fix is to run the rest of the migration. It runs the stopped unit again
from its start, so choose it only when that is what you want; while the
unit's record is in `ptah.checkpoints`, the provider refuses it.
`ptah migrations up` refuses to run a migration in a dirty state at all.

## Verify

<!-- guide: run -->
```console
ptah migrations status --db-url "$MONGODB_URL" --migrations-dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Applied Migrations: 1
```

## The history and transactions

The history is one document in `ptah.history` for each history table Ptah
names, `schema_migrations` by default. It holds every revision:

<!-- guide: mongosh -->
```javascript
db.getCollection("ptah.history").findOne({_id: "schema_migrations"}).revisions.map(r => r.version + " " + r.state).join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
1767225600 APPLIED
```

Each history write is one update of that document, so it is atomic on a
standalone server and on a replica set. When Ptah asks for a transaction over
the history, the provider gives it one of its own: the commit replaces the
document only while nobody changed it since Ptah read it. That is not a
MongoDB transaction, and it never covers the units of a migration. So
`ptah migrations up` runs the units of each file one by one under
`--tx-mode file`, the default, as it does under `none`, and refuses
`--tx-mode all`, which would roll back every file as one. `ptah schema apply`
asks for `--tx-mode none`.

[Migrations on MongoDB](migrations.md#outcomes-and-what-a-rerun-does) lists
every outcome, and
[Using the MongoDB provider with Ptah](usage.md#recover-a-stale-lock-owner)
recovers a lock whose owner stopped.

## Next steps

- [Change a field with expand, backfill and contract](expand-backfill-contract.md)
  uses a backfill that resumes where it stopped.
- Ptah's
  [Repair a dirty revision state](https://docs.ptah.run/edge/versioned/maintain-history/#repair-a-dirty-revision-state)
  describes the repair flags for every engine.
