---
title: Change a field with expand, backfill and contract
description: Add a field to documents a collection already holds, without breaking writers or readers. Loosen the validator, backfill the old documents in bounded batches, check them, then tighten the validator.
type: how-to
sourceMode: source-neutral
audience:
  - database-engineer
  - schema-author
readerQuestion: "How do I add a required field to a MongoDB collection that already holds documents?"
goal: "Add a required field to existing documents in three steps: a permissive validator, a converging bounded backfill, and a tightened validator."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/docop
  - internal/backend/backfill.go
  - internal/plan
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB backfill"
  - "MongoDB validator rollout"
  - "expand and contract MongoDB"
  - "MongoDB schema change versus data change"
overlaps: []
disposition: keep
sidebar:
  order: 6
---

# Change a field with expand, backfill and contract

A declared schema describes a collection: its validator, its indexes, its
options. It says nothing about the documents already in the collection. A
plan that tightens a validator does not touch one document, and MongoDB does
not check the documents a collection already holds against a new validator.
So a change to the shape of documents takes three steps:

1. **Expand.** Loosen the validator so that it accepts the new field, and
   deploy writers that set it.
2. **Backfill.** Set the field on the documents written before the writers
   changed, in a migration file you write.
3. **Contract.** Check the documents, then require the field.

The schema steps are plans of the declared schema. The backfill is a document
operation in a migration file, because no schema difference says how a
document should change. This page adds `emailLower`, the lowercase form of
`email`, to a `users` collection. CI runs every command and file on this
page.

## Prerequisites

- The provider is installed:

  <!-- guide: install -->
  ```console
  ptah providers install mongodb
  ```

- `MONGODB_URL` names a scratch database, and its login may change
  collections and write documents there.

## Starting state

The collection requires `email`. Save the schema as `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "users" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"],
      "properties": {"email": {"bsonType": "string"}}}}
  EOT
}
```

Apply it:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

An application has written five users. To follow along, insert them in
`mongosh`:

<!-- guide: mongosh -->
```javascript
db.users.insertMany([
  {_id: 1, email: "Ada@Example.com"},
  {_id: 2, email: "grace@example.com"},
  {_id: 3, email: "Linus@Example.org"},
  {_id: 4, email: "Barbara@Example.net"},
  {_id: 5, email: "KEN@example.com"}
]).acknowledged
```

## Expand: accept the new field

Declare `emailLower` as an optional string. The validator keeps requiring
`email` alone, so every document that exists stays valid. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "users" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"],
      "properties": {"email": {"bsonType": "string"},
        "emailLower": {"bsonType": "string"}}}}
  EOT
}
```

Review the plan:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Planned schema changes:
Native operation: ptah.run/mongodb/collection
  users: a validation change can refuse writes the collection accepts today (warning)
  Access unchanged: MongoDB collection, index and view metadata grants no privileges
```

The change is one `collMod` of the validator. Ptah rates every validation
change a warning, because it cannot tell a looser rule from a stricter one:
read the rule yourself. Apply it:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Now deploy the writers that set `emailLower` on every insert and update. A
user written from now on carries the field:

<!-- guide: mongosh -->
```javascript
db.users.insertOne({_id: 6, email: "Edsger@Example.nl", emailLower: "edsger@example.nl"}).acknowledged
```

## Backfill: set the field on the old documents

The backfill is a migration file. Save it as
`migrations/1767225600_backfill_email_lower.up.mongodb.json`:

<!-- guide: file migrations/1767225600_backfill_email_lower.up.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "backfill", "collection": "users",
      "filter": {"emailLower": {"$exists": false}},
      "update": [{"$set": {"emailLower": {"$toLower": "$email"}}}],
      "batchSize": {"$numberInt": "2"}, "timeBudget": "10m", "converges": true},
    {"op": "assert", "collection": "users", "filter": {"emailLower": {"$exists": false}}, "expect": "absent"}
  ]
}
```

The backfill is bounded at every level:

- It selects at most `batchSize` `_id`s at a time, in `_id` order, and
  updates the documents among them that still match `filter`. Each batch is
  one `find` and one `update` of at most two documents here; use a size such
  as 1000 on a real collection.
- `timeBudget` stops it between batches once ten minutes have passed. It saves
  the last `_id` it handled in `ptah.checkpoints` after each batch.
- `converges: true` says that the update makes each document stop matching the
  filter: once `emailLower` is set, `$exists: false` no longer matches. So a
  run that stops part of the way resumes after the saved `_id`, and a document
  the new writers already set, such as user 6, is never selected.

When the loop ends, the backfill counts the documents the filter still
matches. A document inserted behind the loop by a writer that was not
deployed yet makes the outcome `UNKNOWN`, and the next run sweeps again from
the first `_id`. The `assert` unit then checks the result once more.

The down file removes the field again. Save it as
`migrations/1767225600_backfill_email_lower.down.mongodb.json`:

<!-- guide: file migrations/1767225600_backfill_email_lower.down.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "update", "collection": "users", "filter": {"emailLower": {"$exists": true}},
      "update": {"$unset": {"emailLower": ""}}, "multi": true,
      "expectedAtMost": {"$numberLong": "1000"}}
  ]
}
```

Hash the directory and run the migration:

<!-- guide: run -->
```console
ptah migrations hash --dir migrations
ptah migrations up --db-url "$MONGODB_URL" --migrations-dir migrations --allow-destructive
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Migrations completed successfully!
Database is now at version: 1767225600
```

Check one of the old documents:

<!-- guide: mongosh -->
```javascript
db.users.findOne({_id: 4}).emailLower
```

Expected output on standard output:

<!-- guide: stdout -->
```text
barbara@example.net
```

## Contract: require the field

Before you require the field, count the documents the stricter validator would
refuse. `$nor` with the new rule matches each document that breaks it:

<!-- guide: mongosh -->
```javascript
db.users.countDocuments({$nor: [{$jsonSchema: {required: ["email", "emailLower"]}}]})
```

Expected output on standard output:

<!-- guide: stdout -->
```text
0
```

A validator rollout on a busy collection can take one more step. With
`validation_action = "warn"`, MongoDB accepts a write the validator refuses and
logs it, so you learn which writers still omit the field before any write
fails. This page goes to the final rule directly. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "users" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email", "emailLower"],
      "properties": {"email": {"bsonType": "string"},
        "emailLower": {"bsonType": "string"}}}}
  EOT
}
```

Apply it:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

## Verify

A write without the field is now refused:

<!-- guide: mongosh -->
```javascript
try {
  db.users.insertOne({_id: 7, email: "Niklaus@Example.ch"})
} catch (e) {
  print(e.message)
}
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Document failed validation
```

The plan reports the schema synced, and the migration history holds the
backfill:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
ptah migrations status --db-url "$MONGODB_URL" --migrations-dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Schema is synced, no changes to be made.
Applied Migrations: 1
```

## Failure modes

- **The backfill stops part of the way**, at its `timeBudget` or when the
  connection breaks. The outcome is `UNKNOWN`, the migration is dirty, and the
  record keeps the last `_id` the backfill handled. Because the backfill
  converges, resume it with
  `ptah migrations repair --version 1767225600 --resume-from 1`: it continues
  after the saved `_id`, as `ptah migrations status` suggests.
- **The update does not take a document out of the filter.** After each
  batch the backfill checks that none of the batch's documents still match.
  When one does, `converges: true` was wrong, and a resumed run would update
  that document again. The run stops as `UNKNOWN` and marks its record as not
  resumable; correct the unit and delete the record before you rerun.
- **The `assert` fails.** A writer still inserts users without the field.
  Deploy it, then rerun.
- **The tightened validator is planned before the backfill ran.** MongoDB
  accepts it, and the old documents stay as they are: a validator checks writes,
  not the documents a collection holds. The first update of an old document
  then fails. Run the backfill first.

[Recover a stopped migration](recover-a-stopped-migration.md) covers an
`UNKNOWN` outcome that is not a converging backfill.

## Next steps

- [Change indexes safely](index-changes.md) before you index the new field.
- [MongoDB document operations](document-operations.md#backfills) is the
  reference for backfills and the other document operations.
