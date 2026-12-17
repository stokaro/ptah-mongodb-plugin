---
title: Using the MongoDB provider with Ptah
description: How a mongodb:// or mongodb+srv:// address reaches a MongoDB database through this provider, which privileges each workflow needs, where the lock and the history live, and how to recover a stale lock or a unit with an unknown outcome.
type: how-to
audience:
  - database-engineer
readerQuestion: "How do I connect Ptah to a MongoDB database through this provider, and how do I recover when a run stops?"
goal: "Connect Ptah to a MongoDB database with the privileges each workflow needs, and recover a stale lock or a unit whose outcome is unknown."
sourceOfTruth:
  - internal/address
  - internal/connect
  - internal/backend/sessions.go
  - internal/backend/inspect.go
  - internal/backend/locks.go
  - internal/backend/history.go
  - internal/backend/operations.go
  - internal/apply
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "mongodb:// URL"
  - "mongodb+srv:// URL"
  - "MongoDB authSource"
  - "MongoDB migration lock"
  - "ptah.checkpoints"
overlaps: []
disposition: keep
sidebar:
  order: 1
---

# Using the MongoDB provider with Ptah

Ptah reaches MongoDB through this provider, provider ID
`github.com/stokaro/ptah-mongodb-plugin`. The provider reads collections,
views and indexes from a live database, compares them with a schema declared
in HCL, plans each change as a typed MongoDB operation, and runs it as one
MongoDB command. It also keeps the migration history and the migration lock in
the target database, and runs versioned migration files in its own format.
Ptah keeps the shared pipeline: reading the schema source, the plan policy, the
migration directory and the command surfaces. MongoDB has no SQL, so the
provider neither reads nor writes SQL.

The engine name is `mongodb`, and `mongodb+srv` is its alias. A `mongodb://`
or `mongodb+srv://` address names it, and so does `--provider-engine mongodb`.

## Install and select the provider

The provider is installed separately from Ptah. Install the newest release
that your Ptah can run:

```console
ptah providers install mongodb
```

Then check that Ptah starts it and that the two speak a common contract:

```console
ptah providers check --provider-engine mongodb --json
```

A release needs a Ptah that speaks provider contract 26.9 or a later 26.x.
Contract 26.8 adds the HCL number attributes this provider claims and the
migration formats an engine declares, and contract 26.9 the file form, in
which the provider renders the units of a migration file without the
collection UUIDs of the database Ptah read. The
[Configure the MongoDB provider](https://docs.ptah.run/edge/extend/providers/mongodb/)
page covers a chosen version, a build of your own selected through a manifest,
and the refusal Ptah prints when the provider is missing. Ptah holds no MongoDB
implementation of its own, so a command that names a MongoDB address without
the provider is refused. [Get started](getting-started.md) shows that refusal,
the install and a first schema apply as commands to run.

`ptah providers install` checks the archive it downloads against the
release's `checksums.txt` before it unpacks it. Each release also carries an
SPDX SBOM per archive and a build provenance attestation for every file
`checksums.txt` lists. To check a file you downloaded yourself:

```console
gh attestation verify ptah-plugin-mongodb_<version>_linux_amd64.tar.gz --repo stokaro/ptah-mongodb-plugin
```

## Write the address

An address is a MongoDB connection string, parsed by the official MongoDB Go
driver:

```text
mongodb://app:secret@db1.example.com:27017,db2.example.com:27017/app?replicaSet=rs0&authSource=admin
mongodb+srv://app:secret@cluster0.example.com/app?authSource=admin
```

The rules the provider adds to the driver's:

- **The path names the target database, and it is required.** Every
  collection, view and index a schema declares, every migration unit and the
  history and lock collections live in that database.
- **`authSource` never stands in for the target.** It names the database that
  holds the login, as the driver reads it. An address without a path is
  refused, even when it carries `authSource`:

  ```text
  the address names no database: write the target database as the URI path, as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target
  ```

- `admin`, `local` and `config` are refused as targets. MongoDB keeps its own
  state there.
- A database name is at most 63 bytes and holds none of `/ \ . " $`, a space
  or a NUL byte.
- `mongodb+srv://` looks up the SRV and TXT records when a session opens. A
  failed lookup is refused before anything connects. Resolving the target
  database for a plan needs no lookup: it reads the path alone.

Credentials, `authMechanism`, `replicaSet`, `tls`, `tlsCAFile`,
`tlsCertificateKeyFile`, timeouts and the other options of the connection
string pass to the driver unchanged, with the meaning the driver gives them.
When the address names no `appName`, the provider reports
`ptah-plugin-mongodb` to the server. A reason the provider writes never quotes
the address, a credential or the driver's error text, so a refusal is safe to
paste into a ticket.

## Sessions and reads

A Ptah session opens one driver client for its address. Opening it runs
`buildInfo` within 20 seconds, which every login may run, and a server that
does not answer opens no session. A login the server refuses opens no session
either: the reason is `the MongoDB server refused the credentials`.

Reads go to the primary whatever `readPreference` the address names, so an
inspection sees the catalog that a change after it acts on. The provider opens
no MongoDB transaction. Each unit is its own command, and a batch can stop part
of the way; [Migrations on MongoDB](migrations.md) says what each outcome
means.

The provider never sends a command a second time on its own, and it turns off
the driver's adaptive retry of an overloaded server. A schema command, such as
`create`, `createIndexes` or `collMod`, goes through the driver's
`runCommand`, which the driver never retries, so it is sent once.

The other writes go through the driver's write methods. On a replica set, the
driver retries a retryable write once after a network error or a primary
change, because `retryWrites` is true unless the address sets it false:

| Write | Command | Retried on a replica set |
| --- | --- | --- |
| A document operation `insert` | `insert`, ordered | yes |
| An `update` or `delete` without `multi` | `update` or `delete` of one document | yes |
| An `update` or `delete` with `multi: true`, and each batch of a backfill | `update` or `delete` of many documents | no |
| The writes to the history, the lock and the checkpoints | `insert`, `update` and `delete` of one document | yes |

A retried write is applied once. The driver sends it again in the same
session with the same transaction number, and the server records which
transaction numbers it applied: it answers a retry of an applied write with
the result of the first attempt and does not apply it again. MongoDB retries no
write of many documents, so the provider reports such a write that fails part
of the way as `UNKNOWN`. A standalone server has no retryable writes, and
there every write is sent once. `retryWrites=false` in the address turns the
retries off everywhere.

Reads retry once in the same way, under `retryReads`, which is also true
unless the address sets it false: `listCollections`, `listIndexes`, the `find`
of a backfill batch and the count of an `assert` or a converging backfill. A
read changes nothing, so a retry is safe.

Writes to the provider's own collections use the `majority` write concern.
Schema commands and document operations use the write concern the address
sets, or the server's default when it sets none.

## Dev databases

The provider offers no dev database. It lists no dev database feature, empties
no scratch database and replays no migration directory. Ptah compares a
declared schema with the inspected target, and the provider plans the changes
offline from what that inspection read. Decoding a schema, comparing and
planning need no connection beyond that inspection, and no credentials of
their own.

## Grant the privileges a workflow needs

Each workflow needs the privilege actions of the commands it runs, on the
target database:

| Workflow | Privilege actions | A built-in role that grants them |
| --- | --- | --- |
| Inspection, comparison and planning | `listCollections` on the database, `listIndexes` on each collection | `read` |
| Applying a schema change | `createCollection`, `dropCollection`, `createIndex`, `dropIndex`, `collMod` | `readWrite` and `dbAdmin` together |
| Versioned migrations | the actions above, and `find`, `insert`, `update` and `remove` on the history, lock and checkpoint collections and on the collections the units name | `readWrite` and `dbAdmin` together |
| A unit that sets `bypassDocumentValidation` | `bypassDocumentValidation` | `dbAdmin` |
| An operation gated on MongoDB 9.0, or a unit with `minFeatureCompatibilityVersion` | `getParameter` on the cluster, to read the feature compatibility version | `clusterMonitor` on `admin` |

`readWrite` lacks `collMod`, and `dbAdmin` lacks the document actions, so a
login that changes schemas needs both roles or a custom role with the same
actions. The roles were read from MongoDB 9.0.9.

A refused read is reported as coverage the inspection lacks, never as an empty
database. When `listCollections` is refused, the whole database is uninspected:
each declared object is undecided rather than created, and nothing is dropped.
When `listIndexes` is refused on one collection, that collection's indexes are
uninspected, with the same result for each of them.

## The lock and the history collections

The provider keeps three collections in the target database:

| Collection | Holds |
| --- | --- |
| `ptah.history` | one document for each history table Ptah names, holding every recorded revision |
| `ptah.locks` | one document for each lock a session holds |
| `ptah.checkpoints` | one record for each document operation that started and has no confirmed outcome yet |

Ptah creates them in its prepare step, before the first migration runs, and
never while it inspects or plans. Each carries a `$jsonSchema` validator whose
title names the provider's layout, such as `ptah.run/mongodb lock layout 1`.
Inspection reports them as the provider's reserved objects, never as drift. A
collection of one of these names without the layout's title belongs to
somebody else, and the provider refuses to use it as its storage. A schema
cannot declare these names, and no migration unit may name them.

The history document's `_id` is the history table Ptah names:
`schema_migrations` unless the run sets `--migrations-table`. The history
document format is in [Migrations on MongoDB](migrations.md). A lock's `_id`
is the lock name Ptah asks for: `ptah_migrate` for a migration run, unless the
run sets `--migration-lock-name`. A lock document looks like this:

```json
{"_id": "ptah_migrate", "owner": "<token>", "acquiredAt": {"$date": {"$numberLong": "1767225600000"}},
 "holder": {"host": "build-7", "pid": {"$numberLong": "4242"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "version": "0.1.0"}}
```

Taking a lock inserts the document, which succeeds only when no lock of that
name exists. The token is known to the owning session alone. Before each unit,
each history write outside a transaction and each commit, the session checks
that the document still holds its token, and runs nothing more when it does
not. Releasing the lock deletes the document only while it holds the token.

A lock never expires, and no session takes over a lock another one holds: a
second run finds it busy. The lock coordinates Ptah runs. It does not stop an application or an
administrator from changing the database.

## Recover a stale lock owner

A lock whose owner stopped without releasing it stays held, and every later
migration finds it busy. To recover:

1. Read the lock in `mongosh`:

   ```javascript
   db.getCollection("ptah.locks").find({_id: "ptah_migrate"})
   ```

   `holder` names the host, the process ID and the provider version that took
   it.
2. Confirm on that host that the process no longer runs. Removing the lock of
   an owner that still runs lets two migrations run at once.
3. Delete the lock by its name and its owner token, so that a lock taken again
   in the meantime stays:

   ```javascript
   db.getCollection("ptah.locks").deleteOne({_id: "ptah_migrate", owner: "<token>"})
   ```

A former owner that resumes after its lock was removed finds the lock lost at
its next check and runs nothing more. Its release deletes nothing.

## Recover a unit with an unknown outcome

A unit is UNKNOWN when it may have changed something and the provider cannot
prove what: the connection broke after the command left, the call timed out
or was canceled, the server reported a write concern error, or an update of
many documents failed part of the way. Ptah stops the migration, and the
provider never runs such a unit again on its own. For a document operation, the
unit's record stays in `ptah.checkpoints`, and a rerun of that unit is refused
until the record is gone. A converging backfill is the exception: it resumes,
unless its record is marked as not resumable. The provider marks it when a
batch leaves a document its update did not take out of the backfill's filter,
because resuming would apply the update to that document again.

To recover:

1. Read the unit's record:

   ```javascript
   db.getCollection("ptah.checkpoints").find()
   ```

   Its `_id` is the unit's change ID and the SHA-256 of its payload. It holds
   the `op`, the `collection` and when the run started, and, for a backfill,
   the batches done and the last `_id` it handled.
2. Check the documents or the objects the unit names, and decide what it
   changed. Finish or undo the change by hand where needed. For a schema
   operation, which leaves no record, inspect the object instead: a collection's
   options and UUID, an index's specification, a view's definition.
3. Delete the record, when there is one:

   ```javascript
   db.getCollection("ptah.checkpoints").deleteOne({_id: "<the _id>"})
   ```

4. Tell Ptah how the migration stands. `ptah migrations repair` with
   `--resume-from` runs the units from the one you name and records the
   migration applied; with `--force`, it records the migration applied without
   running anything, for when you finished it by hand. A resumed unit runs
   again from its start, except a converging backfill, which resumes after the
   last `_id` it saved. `ptah migrations up` refuses a migration in a dirty
   state.

[Repair a dirty revision state](https://docs.ptah.run/edge/versioned/maintain-history/#repair-a-dirty-revision-state)
describes the repair flags for every engine.

## Servers the provider does not change

Before the first command of a batch, the provider identifies the server with
`hello` and `buildInfo`, which any login may run. It refuses to change a
`mongos`, a member of a shard's or of the config servers' replica set, a
FerretDB server, and an address whose hosts belong to Amazon DocumentDB or
Azure Cosmos DB. It prepares no history and takes no lock there either. A
server it cannot identify is refused too. Inspection still works on each of
them. [What the MongoDB provider refuses](limitations.md) lists every refusal
with its disposition.
