---
title: Get started with the MongoDB provider
description: Install the MongoDB provider after Ptah refuses a MongoDB address without it, check it, connect to a database, and apply a first declared schema.
type: tutorial
sourceMode: source-neutral
audience:
  - database-engineer
  - schema-author
readerQuestion: "How do I go from a Ptah that refuses a MongoDB address to a first applied MongoDB schema?"
goal: "Install the MongoDB provider, connect Ptah to a MongoDB database and apply a first declared collection and index."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/address
  - internal/backend/description.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "install MongoDB provider"
  - "ptah providers install mongodb"
  - "MongoDB plugin is installed separately"
overlaps: []
disposition: keep
sidebar:
  order: 0
---

# Get started with the MongoDB provider

This tutorial starts with a Ptah that has no MongoDB provider. It follows the
link Ptah prints when it refuses a MongoDB address, installs the provider,
checks it, and applies a first schema to an empty database. CI runs every
command and file on this page against MongoDB 8.0 and 9.0.

## Prerequisites

- Ptah from a release that speaks provider contract 26.9 or a later 26.x.
- A MongoDB 8.0 or 9.0 server, standalone or a replica set, and a login that
  may create collections and indexes in a scratch database. [Grant the
  privileges a workflow needs](usage.md#grant-the-privileges-a-workflow-needs)
  lists them.
- The database's address in `MONGODB_URL`. The path of the address names the
  target database, and it is required:

  ```console illustration
  export MONGODB_URL="mongodb://app:secret@localhost:27017/shop?authSource=admin"
  ```

## Run a command without the provider

Ask Ptah to inspect the database:

<!-- guide: run -->
```console exits=2
ptah schema inspect --db-url "$MONGODB_URL"
```

Ptah holds no MongoDB implementation of its own, so it refuses the address
before it connects. Expected output on standard error:

<!-- guide: stderr -->
```text
MongoDB is supported through the official Ptah MongoDB plugin, which is installed separately, and no installation was found.
Run `ptah providers install mongodb` to install the newest release this Ptah can run,
or select a provider you verified yourself through the provider manifest: https://docs.ptah.run/edge/extend/providers/mongodb/.
Plugin repository: https://github.com/stokaro/ptah-mongodb-plugin.
```

The link leads to Ptah's
[Configure the MongoDB provider](https://docs.ptah.run/edge/extend/providers/mongodb/)
page, which covers the install command below, a chosen version, and a build
of your own selected through a manifest.

## Install the provider

Install the newest release of the provider that your Ptah can run:

<!-- guide: install -->
```console
ptah providers install mongodb
```

Ptah downloads the release's `ptah-provider.json`, checks the archive for your
platform against the release's `checksums.txt`, and keeps the executable in
your user cache directory. Expected output on standard output:

<!-- guide: stdout -->
```text
Installed github.com/stokaro/ptah-mongodb-plugin <version> for <platform> (mongodb), minimum contract 26.9
```

## Check the provider

Start the provider and check that Ptah and the provider speak a common
contract:

<!-- guide: run -->
```console
ptah providers check --provider-engine mongodb
```

Expected output on standard output:

<!-- guide: stdout -->
```text
github.com/stokaro/ptah-mongodb-plugin <version>: compatible protocol revision 26
```

## Inspect the database again

Run the command Ptah refused:

<!-- guide: run -->
```console
ptah schema inspect --db-url "$MONGODB_URL"
```

The provider connects, reads the collections, views and indexes of the
target database, and writes them as HCL. An empty database has nothing to
write.

## Declare a collection and an index

Save the schema as `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "users" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"],
      "properties": {"email": {"bsonType": "string"}}}}
  EOT
}

mongodb_index "email_1" {
  collection = "users"
  unique     = true

  key {
    path = "email"
    kind = "ascending"
  }
}
```

A validator is a string of canonical Extended JSON, so the BSON types and the
order of its keys are exactly what you write.
[Declaring MongoDB objects](declarations.md) lists every block and attribute.

## Plan and apply the schema

Review what Ptah would change:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Planned schema changes:
Native operation: ptah.run/mongodb/collection
  users: creates a namespace that does not exist (safe)
  Access unchanged: MongoDB collection, index and view metadata grants no privileges
Native operation: ptah.run/mongodb/index
  [namespace=["users"]] email_1: a unique index refuses duplicate writes, and its build fails on duplicates (warning)
  Access unchanged: MongoDB collection, index and view metadata grants no privileges
```

Each change names its effect: creating a collection is safe, and a unique
index is a warning, because its build fails when documents already share a
key. Ptah also prints, on standard error, that the engine offers no schema
validation: MongoDB checks an object only when the command that creates it
runs.

Apply it:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Schema apply completed successfully.
```

Each change ran as one MongoDB command: `create` for the collection, then
`createIndexes` for the index. MongoDB has no transaction around a schema
change, so each command is its own unit, and Ptah asks for `--tx-mode none`
to say that you expect none. Without it, Ptah refuses the plan before it
connects.

## Verify

Plan again. The database now matches the schema:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Schema is synced, no changes to be made.
```

## Clean up

Drop the scratch database in `mongosh` when you are done:

```javascript illustration
db.dropDatabase()
```

## Next steps

- [Write a first migration](first-migration.md) to record schema changes and
  document changes as versioned files.
- [Adopt an existing database](adopt-an-existing-database.md) when the
  database already holds collections.
- [Using the MongoDB provider with Ptah](usage.md) covers addresses,
  authentication, TLS and the privileges each workflow needs.
