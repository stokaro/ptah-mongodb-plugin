# Ptah MongoDB provider

This repository holds the executable provider that serves MongoDB to
[Ptah](https://github.com/stokaro/ptah). Ptah starts it as a subprocess and
talks to it over the experimental provider protocol
([Ptah #4204](https://github.com/stokaro/ptah/issues/4204)). The design is
[Ptah #4205](https://github.com/stokaro/ptah/issues/4205).

**Status: third slice.** The provider runs the declarative schema
workflow: a schema declared in HCL is compared with the inspected database,
planned as typed MongoDB operations with their effects, rendered as native
units and executed, and a live database exports back to HCL. For versioned
migrations it keeps the history and the lock in the target database, reads
and writes migration files in its own format, and runs the document
operations they hold; see [Versioned migrations](#versioned-migrations). It
needs a host of provider contract 26.8 or later: 26.8 added the NUMBER
attribute of HCL claims, which `size`, `max` and `ttl_seconds` use, and the
migration format. MongoDB is not a SQL engine, so the provider lists no
`sql.analyze`.

## What the provider does

- **Sessions.** An address is a MongoDB connection string, `mongodb://` or
  `mongodb+srv://`, parsed by the official Go driver. Its path names the
  target database and is required: `authSource` names the database that holds
  the credentials, never the target, and an address without a path is
  refused. `admin`, `local` and `config` are refused as targets. Reads go to
  the primary whatever the address says. A reason the provider writes never
  quotes the address, a credential or the driver's text.
- **Inspection.** `listCollections` without `nameOnly`, then `listIndexes` on
  each collection, in bounded batches. A failed later batch or a canceled call
  is an error, never a shorter catalog. A command the login may not run is
  reported as uninspected coverage with its reason: a refused
  `listCollections` leaves the database uninspected, a refused `listIndexes`
  leaves that collection's indexes uninspected. Collections MongoDB owns
  (`system.*`, the time-series bucket collections 8.0 lists, Queryable
  Encryption state collections) are reported as objects the provider does not
  describe. Inspection writes nothing, and does not create the database it
  reads.
- **Comparison.** A declared collection, view or index is compared with the
  inspected one after the defaults the server writes are applied to both
  sides: an absent validator, validation level and action, `capped: false`,
  `unique: false`, `hidden: false`, the collation the server expands from a
  locale, the collation an index inherits from its collection, the index
  version and the generated text and 2dsphere index versions, the clustered
  index's version and default name, the time-series granularity and span,
  and the integer type of a size, a limit or a TTL. A TTL of 0 is kept: it
  expires a document at the date it holds, which is not the same as no TTL.
  Each difference becomes a create, drop, modify or replace change, or an
  undecided entry with the reason. The `_id` index and a clustered index are
  never dropped on their own, an index of a time-series collection is never
  changed, and a change MongoDB cannot make in place, such as another shape
  or another collection collation, is undecided rather than planned.
- **Declaration.** The host evaluates HCL and hands the provider the blocks
  it claims; the provider never parses HCL. See
  [Declaring a schema](#declaring-a-schema).
- **Planning.** Each change becomes one or more typed operations, ordered by
  their dependencies. See [Planning and execution](#planning-and-execution).
- **Execution.** Each rendered unit is one MongoDB command, sent once. A
  unit is not atomic with the next, so a batch can stop part way.
- **Export.** A live database encodes to the same blocks a schema declares,
  and decoding the export gives back the inspected objects.
- **Versioned migrations.** History and the migration lock live in the
  target database, migration files are `mongodb.json`, and authored document
  operations run with checkpoints and bounded batches. See
  [Versioned migrations](#versioned-migrations).

### Objects and payloads

The provider describes three kinds of native object:

| Kind | Reference | Payload |
| --- | --- | --- |
| `ptah.run/mongodb/collection` | database, name | the `create` options; an observed collection adds its type and UUID |
| `ptah.run/mongodb/view` | database, name | `viewOn`, `pipeline` and `collation` |
| `ptah.run/mongodb/index` | database, collection, name | the index specification as `createIndexes` takes it |

Names are kept exactly as MongoDB holds them: a dot in a collection name is
part of the name, and case is significant. A collection's UUID is observed
identity, never desired state; a declaration that carries one is refused.

A payload is a BSON document (encoding `bson`, schema version 1). Readable
input and output use canonical Extended JSON v2, which keeps key order,
missing versus null, int32, int64, double and Decimal128, dates versus
timestamps, ObjectId, binary subtypes, regular expressions and nested arrays.
The comparison reads a versioned projection of each payload, such as
`ptah.run/mongodb/collection/projection-v1`. It is kept apart from the
payload, so the interchange format and the comparison rules change
independently.

### Validation levels

A collection's `validationLevel` is `off`, `moderate`, `strict` or
`constraint`, and its `validationAction` is `warn`, `error` or `errorAndLog`.
MongoDB 9.0 added `constraint` and `errorAndLog`; 8.0.40 refuses both with
BadValue. Planning runs offline and does not know the server's line, so an
operation that sets either carries a 9.0 precondition, and execution
refuses it before sending anything when the server is older than 9.0 or its
feature compatibility version is.

## Declaring a schema

A schema is a set of top-level blocks. The label is the object's name; a
second label joins the first with a dot, as a collection name may hold one.
A block names no database: the session's address does.

```hcl
mongodb_collection "users" {
  validator         = <<-EOT
    {"$jsonSchema": {"required": ["email"]}}
  EOT
  validation_level  = "strict"
  validation_action = "error"

  collation {
    locale   = "en"
    strength = 2
  }
}

mongodb_index "email_1" {
  collection = "users"
  unique     = true

  key {
    path = "email"
    kind = "ascending"
  }
}

mongodb_view "adults" {
  view_on  = "users"
  pipeline = <<-EOT
    [{"$match": {"age": {"$gte": {"$numberInt": "18"}}}}]
  EOT
}
```

| Block | Attributes | Children |
| --- | --- | --- |
| `mongodb_collection` | `validator`, `validation_level`, `validation_action`, `capped`, `size`, `max`, `expire_after_seconds`, `change_stream_pre_and_post_images`, `storage_engine`, `index_option_defaults` | `collation`, `clustered_index`, `timeseries` |
| `mongodb_index` | `collection`, `unique`, `sparse`, `hidden`, `partial_filter`, `ttl_seconds`, `wildcard_projection`, `weights`, `default_language`, `language_override` | `key` (repeated, in order), `collation` |
| `mongodb_view` | `view_on`, `pipeline` | `collation` |

A `key` block takes a `path` and a `kind`: `ascending`, `descending`,
`hashed`, `text`, `2dsphere`, `2d`, or `wildcard` on a `$**` path. Keys are
blocks rather than a map because their order is the index's order.

A document an attribute carries, `validator`, `partial_filter`,
`wildcard_projection`, `weights`, `storage_engine`,
`index_option_defaults` or `pipeline`, is canonical Extended JSON v2 text,
read by the provider's own parser: a number names its BSON type, a key
repeated at any depth is refused, and a pipeline keeps its stage order. A
refused block is reported at its position in the source.

**The target database.** The provider resolves the database context from
the address without connecting: it is the URI path, as the session takes
it. Declared objects name no database and bind to that one, and so do the
names their views read. A schema therefore moves between databases
unchanged, and decoding, comparing and planning need no credentials. A view
may read another database through `$lookup`; the plan cannot know what
such a view depends on, so it refuses to drop anything while one is
declared.

Export writes the same blocks, with documents as indented canonical
Extended JSON. What no block declares is reported as a loss, not written:
the `_id` index, which comes with its collection; a clustered index, which
the collection's `clustered_index` block declares; and the indexes of a
time-series collection, which the provider does not manage.

## Planning and execution

Each operation is one MongoDB command:

| Operation | Command | Precondition checked before it is sent |
| --- | --- | --- |
| `createCollection`, `createView` | `create` | none; the server refuses an existing name |
| `modifyCollection` | `collMod` | the collection's UUID, sent as `collectionUUID` |
| `dropCollection` | `drop` | the collection's UUID |
| `createIndex` | `createIndexes` | the collection's UUID, or that the collection the plan creates exists |
| `modifyIndex` | `collMod` with `index` | the UUID and the index's key pattern |
| `dropIndex` | `dropIndexes` | the UUID and the index's key pattern |
| `modifyView` | `collMod` with `viewOn` and `pipeline` | the view's definition as the plan read it |
| `dropView` | `drop` | the view's definition |

There is no raw command. An operation validates its own body, so a unit
cannot carry a command the planner would not write, and `admin`, `local`,
`config`, `system.*` collections, time-series bucket collections and the
`_id` index are refused.

Planning rules:

- collMod changes a validator, its level and action, the pre- and
  post-images setting, a capped collection's size and max, and an index's
  TTL and hidden flag in place. Removing a capped max is refused: collMod
  stores 2147483647 for it.
- A collection's collation, shape or time-series options never change by a
  drop and a create; the change is refused with its reason. A collection is
  dropped only when the host's policy approves the destructive change.
- An index whose key pattern or a fixed option changes is replaced: it is
  dropped and created again, so for a moment the collection has neither.
  A rename is a drop and a create. On one collection, an index is dropped
  before another of the same key pattern is created, since the server
  refuses two that differ only by name, and created before one of another
  key pattern is dropped.
- A unique conversion is two steps, `prepareUnique` and then `unique`. If
  documents share a key, the second step fails, and the index stays
  prepared and refuses new duplicates.
- Views depend on what they read through `viewOn`, `$lookup`,
  `$graphLookup`, `$unionWith`, `$facet` and nested pipelines. A cycle, a
  `$out` or a `$merge` at any depth, and dropping what a declared view reads
  are refused.
- The 9.0 `constraint` level is reached only from `strict` after
  `prepareConstraintValidationLevel`, and under it the validator cannot
  change. Raising a collection to it sets the other options and `strict`
  first, then prepares, then sets the level. Changing its validator takes
  four steps: lower to `strict`, change the validator, prepare, restore.
  The first of them is destructive, because enforcement is weaker until the
  last one runs.

Effects use the SDK's vocabulary. Destructive: dropping a collection,
creating a TTL index or shortening a TTL, lowering a capped limit, and the
step that lowers the constraint level. Behavioral: creating a unique index,
a validation change or the constraint preparation, the pre- and post-images
setting, hiding an index or converting it to unique, dropping an index or a
view, changing a view. Additive: creating a collection, a view or a plain index, and
raising a capped limit.

Outcomes:

- Before the first command of a batch, whether it holds planned operations,
  the units of a migration file or both, the provider refuses to change a
  mongos, a member of a shard's or the config servers' replica set, a
  FerretDB server (a `ferretdb` field in `buildInfo`), and an address whose
  hosts are Amazon DocumentDB or Azure Cosmos DB. It prepares no history and
  takes no lock there either. Inspection still works there. A shard or
  config server member is told apart by `hello`, which any client may run:
  on 8.0.40 and 9.0.9 its reply carries `isImplicitDefaultMajorityWC` on a
  mongod started with `--shardsvr` or `--configsvr`, and on no other
  mongod.
- A stale precondition, or a server error that proves the command did
  nothing, stops the batch: `NOT_APPLIED` when it is the first unit,
  `PARTIAL` after others ran.
- A network error, a timeout or a cancellation after the command left is
  `UNKNOWN`, and so is a server error that does not prove the command did
  nothing: an interruption, a step-down, a shutdown or a time limit. The
  provider never sends a command twice, and the driver's adaptive retry is
  off. Measured on 8.0.40 and 9.0.9: a canceled call closes the connection
  and the server finishes an index build anyway; a deadline is sent as
  `maxTimeMS`, and the server aborts the build.
- A reason names the command and the object and never quotes the address,
  a credential, a document or the driver's text.

## Versioned migrations

A host of contract 26.8 that lists `units.migration-split` and
`units.migration-format` reads and writes the provider's own migration
files. Each file is canonical Extended JSON v2 with the extension
`mongodb.json`, as in `20260101000000_plans.up.mongodb.json`. The host keeps
the history of applied files and its lock in the target database; the
provider runs each unit of a file outside any transaction. Planned
operations and the units of a file run through one executor, so a batch of
either kind has the refusals and outcomes of
[Planning and execution](#planning-and-execution), and a session that lost
its lock runs no further unit of either.

### The file format

A file is one document with three fields: `formatVersion`, which is
`{"$numberInt": "1"}`; `provider`, this provider's ID; and `units`, the
units in the order they run. Each unit is a document whose `op` names what
it does. This file checks a precondition, inserts two documents, updates
the users that have no plan, backfills a derived field in batches, deletes
expired sessions and checks the result:

<!-- example: 20260101000000_plans.up.mongodb.json -->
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
      "update": {"$set": {"plan": "free"}}, "multi": true},
    {"op": "backfill", "collection": "users", "minServerVersion": "8.0",
      "filter": {"emailLower": {"$exists": false}},
      "update": [{"$set": {"emailLower": {"$toLower": "$email"}}}],
      "batchSize": {"$numberInt": "1000"}, "timeBudget": "10m", "converges": true},
    {"op": "delete", "collection": "sessions",
      "filter": {"expiresAt": {"$lt": {"$date": {"$numberLong": "1767225600000"}}}}, "multi": true},
    {"op": "assert", "collection": "plans", "filter": {}, "count": {"$numberLong": "2"}}
  ]
}
```

Every number names its type and a date is `{"$date": {"$numberLong":
"..."}}`: relaxed Extended JSON, such as a bare `1` or an ISO date string, is
refused, because it does not say which BSON type the author meant. A key that
repeats in one document, a field the format does not define, an unknown `op`
and another `formatVersion` are refused too. A refusal names the byte range
of the unit at fault.

Whitespace between the tokens is free. When the host writes a file from a
plan, each unit is one line of canonical Extended JSON, and the same plan
always gives the same bytes.

### Operations

Every operation names its `collection` in the session's database. The
collections MongoDB owns (`system.*` and the others inspection does not
describe) and the provider's own collections, `ptah.history`, `ptah.locks`
and `ptah.checkpoints`, are refused. No operation runs a command the author
names: there is no `runCommand`, and a filter, update or pipeline that holds
`$where`, `$function`, `$accumulator`, a JavaScript value, `$out` or
`$merge` is refused.

| `op` | Fields | Runs |
| --- | --- | --- |
| `insert` | `documents`, from 1 to 10000 | `insert`, ordered |
| `update` | `filter`, `update`, `multi` | `update` of the first match, or of every match with `multi` |
| `delete` | `filter`, `multi` | `delete` of the first match, or of every match with `multi` |
| `assert` | `filter`, and `count` or `expect` (`exists`, `absent`) | a count of the matches, no further than the expectation needs |
| `backfill` | `filter`, `update`, `batchSize` (1 to 10000), `timeBudget`, `converges` | batches of `update` in `_id` order, described below |

An `update` is a document of update operators, such as `{"$set": ...}`, or
an update pipeline of `$addFields`, `$set`, `$project`, `$unset`,
`$replaceRoot` and `$replaceWith` stages. A document without operators would
replace each match and is refused. `bypassDocumentValidation: true` is
accepted on `insert`, `update` and `backfill`, and only where the file
writes it.

Every operation also takes preconditions, checked again each time the unit
runs: `collectionUUID`, a binary value of subtype 4 that the collection's
UUID must equal, so a unit written for one collection never runs on a
collection dropped and created again under its name; `minServerVersion`; and
`minFeatureCompatibilityVersion`. A unit whose collection does not exist, or
is a view, does not run: a document operation never creates a collection.

A file the host writes from a plan holds the plan's schema operations as
`native` units: the operation's value as the plan carried it, with its kind,
schema version, owner, definition digest and BSON payload, such as

```json
{"op":"native","kind":"ptah.run/mongodb/collection","schemaVersion":{"$numberLong":"1"},"owner":{"engine":"mongodb","kind":"ptah.run/mongodb/collection","name":"users"},"definitionSha256":"21dc80817815a4368ae3d55943d6e63879a304c05c40cb02dda6f13b18f61718","payload":{"op":"createCollection","collection":"users","body":{"validator":{"email":{"$type":"string"}}}}}
```

A `native` unit runs as the operation would from a plan, with the checks of
[Planning and execution](#planning-and-execution). The provider writes a
unit only when it reads back unchanged, and refuses to encode anything else.
A document operation is never written as a `native` unit.

### Outcomes

The host records a unit as in flight, runs it, then records it as applied,
so a migration that stops resumes at the unit that did not finish. What the
provider reports for a unit decides what the host may do next:

- **Applied.** The server confirmed the write.
- **Not applied.** The unit is proven to have changed nothing: a
  precondition or an assertion does not hold, or the server refused a write
  that changes one document, or a whole insert before its first document.
  The unit can run again once the cause is fixed.
- **Unknown.** The unit may have changed something: the connection broke,
  the call timed out or was canceled after the write was sent, the server
  reported a write concern error, or an update or delete of many documents
  failed part of the way. The server reports such an update as changing no
  document when it changed some (measured on 8.0.40 and 9.0.9: a
  `multi` update that fails validation on the 51st document reports
  `nModified: 0` and leaves 50 documents changed), so the provider never
  reports it as not applied.

Before it sends an `insert`, `update`, `delete` or `backfill`, the provider
writes a record of the unit to `ptah.checkpoints`, keyed by the unit's change
ID and the SHA-256 of its payload, and deletes the record once the outcome is
confirmed. A record that outlives its run marks a unit whose effect is
unknown. A rerun of such a unit is refused, with a reason that asks for the
recovery below, except a converging backfill, which resumes.

### Backfills

A backfill selects up to `batchSize` `_id`s that match `filter`, in `_id`
order after the last `_id` it handled, updates the documents among them that
still match `filter`, and saves the last `_id` in its record. It repeats
until a batch selects nothing. Between batches it stops at its `timeBudget`,
when the host cancels the call, or when the session lost its lock; the work
done so far stays saved and the outcome is unknown, so the host stops.

Write a backfill so that a rerun is harmless:

- Declare `converges: true` only when the update makes each document stop
  matching the filter, as setting a field the filter requires to be missing
  does. A converging backfill resumes after the saved `_id` when it runs
  again, and when its loop ends it counts the documents the filter still
  matches. If any match, such as a document inserted behind the loop, the
  outcome is unknown and the next run sweeps again from the first `_id`.
- A converging backfill needs a non-empty filter.
- A backfill without `converges` runs once. If it stops part of the way, a
  rerun is refused until an operator checks the documents and deletes its
  record.
- A time-series collection has no `_id` index to walk and is refused.

### Recovering a unit with an unknown outcome

1. Read the unit's record in the target database:
   `db.getCollection("ptah.checkpoints").find()`. Its `_id` is the change ID
   and the payload's digest; it holds the `op`, the `collection`, when the
   run started and, for a backfill, the batches done and the last `_id`.
2. Check the documents the unit names and decide what it changed. Finish or
   undo the change by hand where it is needed.
3. Delete the record:
   `db.getCollection("ptah.checkpoints").deleteOne({_id: "<the _id>"})`.
4. Run the migration again. The unit runs once more from the start, so make
   sure that is what you want, or mark it applied with the host's history
   tools instead.

### History and locks

The history is the `ptah.history` collection, with one document for each
history table the host names:

```json
{"_id": "ptah_schema_migrations", "version": {"$numberLong": "3"}, "revisions": [
  {"version": "20260101000000", "description": "plans", "state": "APPLIED", "direction": "UP",
   "applied": {"$numberLong": "6"}, "total": {"$numberLong": "6"}, "error": "", "errorStatement": "",
   "executionNanoseconds": {"$numberLong": "41000000"}, "checksum": "...",
   "appliedAt": {"seconds": {"$numberLong": "1767225600"}, "nanos": {"$numberInt": "0"}},
   "operatorVersion": "..."}
]}
```

Every write is one update of that document, so it is atomic on a standalone
server and a replica set alike, and raises `version` by one. A host's
compare-and-swap of one revision matches the revision it expects inside the
document: it applies only while that revision is stored unchanged, or, for
an insertion, while no revision of its version is, so writers of other
revisions never make it fail. A host transaction holds the history it read
and replaces the document at commit only while `version` is still the value
it read; a commit that finds the history changed writes nothing and reports
the transaction rolled back, so the host can retry it.

A lock is a document of `ptah.locks`:

```json
{"_id": "<lock name>", "owner": "<token>", "acquiredAt": {"$date": {"$numberLong": "..."}},
 "holder": {"host": "build-7", "pid": {"$numberLong": "4242"}, "provider": "github.com/stokaro/ptah-mongodb-plugin", "version": "..."}}
```

Taking a lock inserts the document, which succeeds only when none of that
name exists; the token is known to the owning session alone. Before each
unit, each history write outside a transaction and each commit, the session
checks that the document still holds its token, and runs nothing more when
it does not. Releasing the lock deletes the document only while it holds the
token. A lock never expires and is never taken over.

The host creates the three collections in its prepare step, never while it
inspects or plans. Each carries a validator whose `$jsonSchema` title names
the provider's layout. Inspection reports them as the provider's reserved
objects, never as drift; a collection of one of those names without the
layout is an ordinary collection, and the provider refuses to use it as its
storage.

### Recovering a stale lock

A lock whose owner stopped without releasing it stays held, and every
migration finds it busy. To recover:

1. Read the lock: `db.getCollection("ptah.locks").find({_id: "<lock name>"})`.
   `holder` names the host and the process that took it.
2. Confirm that this process no longer runs. Removing the lock of an owner
   that still runs lets two migrations run at once.
3. Delete the lock by its name and owner token, so a lock taken again in the
   meantime is left alone:
   `db.getCollection("ptah.locks").deleteOne({_id: "<lock name>", owner: "<token>"})`.

A former owner that resumes after the lock was removed finds the lock lost
at its next check and runs nothing more; its release deletes nothing.

## Use a build of your own

```sh
GOWORK=off CGO_ENABLED=0 go build -o bin/ptah-plugin-mongodb ./cmd/ptah-plugin-mongodb
shasum -a 256 bin/ptah-plugin-mongodb
```

```json
{
  "format_version": 2,
  "providers": [{
    "executable": "/absolute/path/to/bin/ptah-plugin-mongodb",
    "sha256": "<the digest>",
    "provider_id": "github.com/stokaro/ptah-mongodb-plugin",
    "engines": [{"id": "mongodb"}]
  }]
}
```

The SDK's conformance suite checks the provider as a host that requires
inspection, rendering and execution, its default:

```sh
go run ptah.run/provider-sdk/cmd/ptah-provider-conformance@v0.52.0 \
  -executable bin/ptah-plugin-mongodb \
  -provider-id github.com/stokaro/ptah-mongodb-plugin
```

With `PTAH_CONFORMANCE_ADDRESS` set to the address of a database the suite
may change, it also opens sessions there, contends for a lock, runs
transactions and executes units.

## Build and test

The module pins the published SDK, `ptah.run/provider-sdk`, at v0.52.0, which
speaks provider contract 26.8. It needs neither the Ptah source nor a local
SDK checkout and has no `replace` directive.

```sh
GOWORK=off go test -race ./...
GOWORK=off make lint
```

The live tests need a MongoDB server. Each test creates a database of its own
and drops it when it ends. The variables name the server and what the tests
expect of it; a live test without them fails rather than skips:

| Variable | Value |
| --- | --- |
| `PTAH_MONGODB_TEST_URI` | a URI of the server; each test replaces its path with the test's database |
| `PTAH_MONGODB_TEST_LINE` | `8.0` or `9.0`, the server's release line |
| `PTAH_MONGODB_TEST_TOPOLOGY` | `standalone` or `replicaset` |
| `PTAH_MONGODB_TEST_AUTH` | `enforced` when the server checks privileges, `none` otherwise |
| `PTAH_MONGODB_TEST_SHARD_URI` | a URI of a member of a shard's replica set of the same line, which the provider must not change |

With `enforced`, the URI carries a root login with `authSource=admin`, and the
privilege test creates users with limited roles in its database.

```sh
docker run -d --name mongodb -p 27017:27017 \
  -e MONGO_INITDB_ROOT_USERNAME=root -e MONGO_INITDB_ROOT_PASSWORD=secret mongo:9.0
sh scripts/start-shard-member.sh mongo:9.0
PTAH_MONGODB_TEST_URI='mongodb://root:secret@127.0.0.1:27017/?authSource=admin' \
PTAH_MONGODB_TEST_SHARD_URI='mongodb://127.0.0.1:27018/?replicaSet=sh0' \
PTAH_MONGODB_TEST_LINE=9.0 PTAH_MONGODB_TEST_TOPOLOGY=standalone PTAH_MONGODB_TEST_AUTH=enforced \
  GOWORK=off sh scripts/run-live-tests.sh
```

For a single-node replica set, start `mongod --replSet rs0 --bind_ip_all`,
run `rs.initiate` with the address the tests connect to, and add
`?replicaSet=rs0` to the URI. `scripts/start-shard-member.sh` starts the
shard member, `mongod --shardsvr --replSet sh0`, in a container named
`mongodb-shard` on port 27018. `.github/workflows/ci.yml` runs both topologies
of both lines. `scripts/run-live-tests.sh` needs `jq`, and fails a run in
which any test skipped.

The integration tests that need no server run with `-run OfflineSubprocess`.
`PTAH_MONGODB_PROVIDER_BIN` names a prebuilt provider for the integration
tests; without it they build one.

## Releases

A tag that starts with `v` runs `.github/workflows/release.yml`, which
publishes a GitHub release through GoReleaser (`.goreleaser.yaml`). Each
release carries one archive per platform, `checksums.txt`,
`release-lines.json`, and `ptah-provider.json`, which a host reads to choose
the newest release whose minimum provider contract it meets:

```text
ptah-plugin-mongodb_<version>_<os>_<arch>.tar.gz   (.zip on Windows)
checksums.txt
release-lines.json
ptah-provider.json
```

`<version>` is the tag without the leading `v`. The platforms are linux,
darwin and windows on amd64 and arm64. The binaries are built with
`CGO_ENABLED=0` and `-trimpath`.

## License

MIT. See `LICENSE`.
