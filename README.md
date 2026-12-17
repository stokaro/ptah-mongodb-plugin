# Ptah MongoDB provider

This repository holds the executable provider that serves MongoDB to
[Ptah](https://github.com/stokaro/ptah). Ptah starts it as a subprocess and
talks to it over the experimental provider protocol
([Ptah #4204](https://github.com/stokaro/ptah/issues/4204)). The design is
[Ptah #4205](https://github.com/stokaro/ptah/issues/4205).

**Status: first slice.** The provider opens sessions, inspects a database's
collections, views and indexes, and compares a declared state with the
inspected one. It plans, renders and applies nothing yet, and keeps no
migration history. MongoDB is not a SQL engine: the provider lists none of
the SQL services a Ptah host of provider contract 26.7 requires of every
provider (`schema.render`, `units.execute`, `sql.analyze`), so such a host
refuses to start it. Contract 26.8 drops that requirement.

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
MongoDB 9.0 added `constraint` and `errorAndLog`; 8.0 refuses both. The
comparison does not know the server's line, so planning against an 8.0 server
must refuse them; that belongs to the planning slice.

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

A host of contract 26.7 refuses the provider at the handshake, as described
above. The SDK's conformance suite checks it as a host that requires
inspection alone:

```sh
go run ptah.run/provider-sdk/cmd/ptah-provider-conformance@v0.51.0 \
  -executable bin/ptah-plugin-mongodb \
  -provider-id github.com/stokaro/ptah-mongodb-plugin \
  -require schema.inspect
```

## Build and test

The module pins the published SDK, `ptah.run/provider-sdk`, at v0.51.0, which
speaks provider contract 26.7. It needs neither the Ptah source nor a local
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
