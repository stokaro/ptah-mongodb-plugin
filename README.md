# Ptah MongoDB provider

This repository holds the executable provider that serves MongoDB to
[Ptah](https://github.com/stokaro/ptah). Ptah starts it as a subprocess and
talks to it over the experimental provider protocol
([Ptah #4204](https://github.com/stokaro/ptah/issues/4204)). The design is
[Ptah #4205](https://github.com/stokaro/ptah/issues/4205).

**Status: second slice.** The provider runs the declarative schema
workflow: a schema declared in HCL is compared with the inspected database,
planned as typed MongoDB operations with their effects, rendered as native
units and executed, and a live database exports back to HCL. It keeps no
migration history yet, takes no locks, and reads no migration files or
document operations. It needs a host of provider contract 26.8 or later:
26.8 added the NUMBER attribute of HCL claims, which `size`, `max` and
`ttl_seconds` use. MongoDB is not a SQL engine, so the provider lists no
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

- Before the first command the provider refuses to change a mongos, a
  FerretDB server (a `ferretdb` field in `buildInfo`), and an address whose
  hosts are Amazon DocumentDB or Azure Cosmos DB. Inspection still works
  there.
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

With `enforced`, the URI carries a root login with `authSource=admin`, and the
privilege test creates users with limited roles in its database.

```sh
docker run -d --name mongodb -p 27017:27017 \
  -e MONGO_INITDB_ROOT_USERNAME=root -e MONGO_INITDB_ROOT_PASSWORD=secret mongo:9.0
PTAH_MONGODB_TEST_URI='mongodb://root:secret@127.0.0.1:27017/?authSource=admin' \
PTAH_MONGODB_TEST_LINE=9.0 PTAH_MONGODB_TEST_TOPOLOGY=standalone PTAH_MONGODB_TEST_AUTH=enforced \
  GOWORK=off sh scripts/run-live-tests.sh
```

For a single-node replica set, start `mongod --replSet rs0 --bind_ip_all`,
run `rs.initiate` with the address the tests connect to, and add
`?replicaSet=rs0` to the URI. `.github/workflows/ci.yml` runs both topologies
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
