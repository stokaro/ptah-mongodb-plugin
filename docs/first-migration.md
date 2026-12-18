---
title: Write a first MongoDB migration
description: Generate a versioned migration file in the provider's native format, read its units, add a document operation of your own, hash the directory, and run it.
type: tutorial
sourceMode: source-neutral
audience:
  - database-engineer
  - schema-author
readerQuestion: "How do I record a MongoDB schema change and a document change as versioned migration files and run them?"
goal: "Generate a native migration file, add an authored document operation, and run both with ptah migrations up."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/migration
  - internal/docop
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "mongodb.json migration"
  - "ptah migrations generate MongoDB"
  - "MongoDB document migration"
overlaps: []
disposition: keep
sidebar:
  order: 5
---

# Write a first MongoDB migration

A migration directory records changes as versioned files that Ptah runs in
order and records in a history. This tutorial generates a file from a
declared schema, adds a document operation you write yourself, and runs both.
[Migrations on MongoDB](migrations.md) is the reference for the file format
and every operation. CI runs every command and file on this page.

## Prerequisites

- The provider is installed, as in
  [Get started with the MongoDB provider](getting-started.md):

  <!-- guide: install -->
  ```console
  ptah providers install mongodb
  ```

- `MONGODB_URL` names an empty scratch database, and its login may create
  collections and write documents there.

## Generate a migration from the schema

Save the schema as `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "plans" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["seats"],
      "properties": {"seats": {"bsonType": "int", "minimum": {"$numberInt": "1"}}}}}
  EOT
}
```

Generate the migration that brings the database to it:

<!-- guide: run -->
```console
ptah migrations generate --schema-file schema.hcl --db-url "$MONGODB_URL" --migrations-dir migrations --name create_plans
```

Ptah compares the schema with the database and writes the plan as a pair of
files in the provider's format, which ends in `.mongodb.json`. The version
is the time the file was generated:

<!-- guide: run -->
```console
ls migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
<version>_create_plans.down.mongodb.json
<version>_create_plans.up.mongodb.json
```

## Read the native file

A file of this format is one document of canonical Extended JSON, not SQL.
Each planned operation is one `native` unit, the typed operation the plan
carried, with the digest of the definition it expects:

<!-- guide: run -->
```console
cat migrations/*_create_plans.up.mongodb.json
```

Expected output on standard output:

<!-- guide: stdout -->
```text
"formatVersion": {"$numberInt": "1"},
"provider": "github.com/stokaro/ptah-mongodb-plugin",
{"op":"native","kind":"ptah.run/mongodb/collection",
"payload":{"op":"createCollection","collection":"plans","body":{"validator":
```

The down file drops the collection again. A down file restores definitions,
never documents.

## Add a document operation

A schema difference says nothing about documents, so Ptah never generates a
document operation. You write it. Save this file as
`migrations/2000000000_seed_plans.up.mongodb.json`. Its version sorts after
the generated file's, so it runs second. For a file of your own outside this
guide, take the current Unix time, `date +%s`, as Ptah does for the files it
writes. `ptah migrations create` writes empty SQL files only, so a file of
this format is named by hand:

<!-- guide: file migrations/2000000000_seed_plans.up.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "insert", "collection": "plans", "documents": [
      {"_id": "free", "seats": {"$numberInt": "1"}},
      {"_id": "team", "seats": {"$numberInt": "10"}}
    ]},
    {"op": "assert", "collection": "plans", "filter": {}, "count": {"$numberLong": "2"}}
  ]
}
```

Every number names its BSON type: `seats` is an `int`, which is what the
validator asks for. A bare `10` would be refused, because it does not say
which type you meant.

Every migration has a down file too. Ptah derives no reverse of a document
operation, so write the compensating unit yourself. A delete of many
documents states `expectedAtMost`, the most documents its filter may match;
the provider counts them first and deletes nothing when there are more. Save
it as `migrations/2000000000_seed_plans.down.mongodb.json`:

<!-- guide: file migrations/2000000000_seed_plans.down.mongodb.json -->
```json
{
  "formatVersion": {"$numberInt": "1"},
  "provider": "github.com/stokaro/ptah-mongodb-plugin",
  "units": [
    {"op": "delete", "collection": "plans", "filter": {"_id": {"$in": ["free", "team"]}}, "multi": true,
      "expectedAtMost": {"$numberLong": "2"}}
  ]
}
```

Ptah hashes each file byte for byte, so write `ptah.sum` after you add or
edit one:

<!-- guide: run -->
```console
ptah migrations hash --dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Wrote migrations/ptah.sum
4 migration file(s) hashed
```

## Run the migrations

Run the pending files:

<!-- guide: run -->
```console
ptah migrations up --db-url "$MONGODB_URL" --migrations-dir migrations --allow-destructive
```

Ptah's data-safety gate reads SQL and cannot judge a file of this format, so
it refuses to run one without `--allow-destructive`. Review each pending file
before you pass the flag. Before the first unit, Ptah creates the history and
lock collections in the target database and takes the migration lock.

Check the history:

<!-- guide: run -->
```console
ptah migrations status --db-url "$MONGODB_URL" --migrations-dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Applied Migrations: 2
```

## Verify

Count the documents in `mongosh`:

<!-- guide: mongosh -->
```javascript
db.plans.countDocuments()
```

Expected output on standard output:

<!-- guide: stdout -->
```text
2
```

## Roll back the seed

`ptah migrations down` runs the down file of the newest applied migration.
`--limit 1` rolls back that one, and `--confirm` answers the prompt:

<!-- guide: run -->
```console
ptah migrations down --db-url "$MONGODB_URL" --migrations-dir migrations --limit 1 --confirm
ptah migrations status --db-url "$MONGODB_URL" --migrations-dir migrations
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Applied Migrations: 1
```

The delete removed the two plans, and the collection stays:

<!-- guide: mongosh -->
```javascript
db.plans.countDocuments()
```

Expected output on standard output:

<!-- guide: stdout -->
```text
0
```

## Next steps

- [Change a field with expand, backfill and contract](expand-backfill-contract.md)
  when the documents already in a collection must change.
- [Recover a stopped migration](recover-a-stopped-migration.md) when a unit's
  outcome is unknown.
