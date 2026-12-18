# Ptah MongoDB provider

This repository holds the executable provider that serves MongoDB to
[Ptah](https://github.com/stokaro/ptah). Ptah starts it as a subprocess and
talks to it over the experimental provider protocol
([Ptah #4204](https://github.com/stokaro/ptah/issues/4204)). The design is
[Ptah #4205](https://github.com/stokaro/ptah/issues/4205).

**Status: experimental.** The provider runs the schema workflow: a schema
declared in HCL is compared with the inspected database, planned as typed
MongoDB operations with their effects, rendered as native units and executed,
and a live database exports back to HCL. For versioned migrations it keeps the
history and the lock in the target database, reads and writes migration files
in its own format, `mongodb.json`, and runs the document operations they hold.
It needs a host of provider contract 26.9 or later, which carries the HCL
NUMBER attribute that `size`, `max` and `ttl_seconds` use, engine-declared
migration formats, and the FILE form of Render, in which the provider writes
the units of a migration file without the collection UUIDs of the planned
database. MongoDB is not a SQL engine, so the provider lists no
`sql.analyze`.

## Documentation

The user documentation lives in [`docs/`](docs/README.md) and is published on
docs.ptah.run with Ptah's own pages:

| Page | Answers |
| --- | --- |
| [Get started with the MongoDB provider](docs/getting-started.md) | the refusal without the provider and its setup link, installing and checking the provider, a first schema apply |
| [Adopt an existing MongoDB database](docs/adopt-an-existing-database.md) | the inventory with `ptah schema inspect`, export to HCL, managing a subset, a rename |
| [Write a first MongoDB migration](docs/first-migration.md) | a generated `mongodb.json` file, an authored document operation, hashing and running the directory |
| [Change a field with expand, backfill and contract](docs/expand-backfill-contract.md) | schema changes against document changes, a validator rollout, a converging bounded backfill |
| [Change MongoDB indexes safely](docs/index-changes.md) | a unique index on duplicates, TTL deletion, a key change, hiding and dropping an index |
| [Recover a stopped MongoDB migration](docs/recover-a-stopped-migration.md) | an `UNKNOWN` unit, its checkpoint, `ptah migrations repair`, the history and transactions |
| [Using the MongoDB provider with Ptah](docs/usage.md) | installing the provider, the address and `authSource`, sessions and reads, privileges by workflow, the lock and the history collections, recovering a stale lock or a unit with an unknown outcome |
| [Declaring MongoDB objects](docs/declarations.md) | the `mongodb_collection`, `mongodb_index` and `mongodb_view` blocks, canonical Extended JSON documents, index keys, what a schema owns, absent objects, renames, the target database, export |
| [Migrations on MongoDB](docs/migrations.md) | planned operations and their effects, the `mongodb.json` file, generating and running migrations, outcomes, down migrations, the history document |
| [MongoDB document operations](docs/document-operations.md) | the `insert`, `update`, `delete`, `assert` and `backfill` units, the bound on writes of many documents, preconditions, checkpoints, backfills |
| [What the MongoDB provider refuses](docs/limitations.md) | the disposition of each feature area, the changes MongoDB refuses and those the provider does not plan, the servers it does not change, support by release line |
| [MongoDB commands per workflow](docs/performance.md) | the commands inspect, plan, apply and a backfill send, and what makes them grow |

The guides are runnable: `TestHostGuides` follows each of them against a live
server in CI, as [Build and test](#build-and-test) describes.

### Recovery

A refusal that sends you to this README for a stale lock or for a unit whose
outcome is unknown means these procedures:

- [Recover a stale lock owner](docs/usage.md#recover-a-stale-lock-owner);
- [Recover a unit with an unknown outcome](docs/usage.md#recover-a-unit-with-an-unknown-outcome).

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
    "engines": [{"id": "mongodb", "aliases": ["mongodb+srv"]}]
  }]
}
```

The SDK's conformance suite checks the provider as a host that requires
inspection, rendering and execution, its default. `conformance/fixtures.json`
holds the offline calls it sends, each answered or refused as the file says,
the model identities of earlier releases, and the changes of the live part:

```sh
go run ptah.run/provider-sdk/cmd/ptah-provider-conformance@v0.53.0 \
  -executable bin/ptah-plugin-mongodb \
  -provider-id github.com/stokaro/ptah-mongodb-plugin \
  -fixtures conformance/fixtures.json
```

With `PTAH_CONFORMANCE_ADDRESS` set to the address of a database the suite
may change, it also opens sessions there, contends for a lock, runs
transactions and executes units.

The integration tests give the suite the same calls and changes, from
`internal/conformancefixture`. After changing them, rewrite the file with
`go run ./cmd/conformance-fixtures`; a unit test fails while the two differ.
The command keeps the model identities the file records and adds the
provider's own.

## Build and test

The module pins the published SDK, `ptah.run/provider-sdk`, at v0.53.0, which
speaks provider contract 26.9. It needs neither the Ptah source nor a local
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
  GOWORK=off sh scripts/run-live-tests.sh -skip '^TestHost'
```

For a single-node replica set, `scripts/start-replica-set.sh mongo:9.0 27019`
starts `mongod --replSet rs0` in a container named `mongodb-rs` on the port
it is given and initiates the set; the URI is then
`mongodb://127.0.0.1:27019/?replicaSet=rs0`. `scripts/start-shard-member.sh`
starts the shard member, `mongod --shardsvr --replSet sh0`, in a container
named `mongodb-shard` on port 27018. `.github/workflows/ci.yml` runs both
topologies of both lines. `scripts/run-live-tests.sh` needs `jq`, and fails a
run in which any test skipped.

The host tests, `TestHost*` in `integration/host_*_e2e_test.go`, drive a
`ptah` binary as a user does, against the same servers and with the same
variables. `PTAH_HOST_TEST_BIN` names the binary by its absolute path; a host
test without it fails. Each test writes a manifest that pins the provider it
builds. The host has to speak the provider's contract, 26.9 or a later 26.x:
Ptah v0.43.0 or a later release, or a build of Ptah's master:

```sh
git clone https://github.com/stokaro/ptah ../ptah-host
(cd ../ptah-host && GOWORK=off CGO_ENABLED=0 go build -o "$PWD/ptah" ./cmd/ptah)
PTAH_HOST_TEST_BIN="$PWD/../ptah-host/ptah" \
PTAH_MONGODB_TEST_URI='mongodb://root:secret@127.0.0.1:27017/?authSource=admin' \
PTAH_MONGODB_TEST_SHARD_URI='mongodb://127.0.0.1:27018/?replicaSet=sh0' \
PTAH_MONGODB_TEST_LINE=9.0 PTAH_MONGODB_TEST_TOPOLOGY=standalone PTAH_MONGODB_TEST_AUTH=enforced \
  GOWORK=off sh scripts/run-live-tests.sh -run '^TestHost'
```

The host job of `.github/workflows/ci.yml` builds the newest qualifying Ptah
release and Ptah's master, and runs the host tests on both topologies of both
lines. A change that needs an unmerged host change names the host branch in
`.github/host-ref`; the job then builds that branch too, and
`.github/workflows/host-ref.yml` fails once no open pull request comes from
it, so the file goes when the host change merges.

`TestHostGuides` in `integration/host_guides_e2e_test.go` runs the guides in
`docs/` the same way. It reads the blocks a page marks with a
`<!-- guide: ... -->` comment, saves each file, runs each command under `sh`
with `ptah` first on `PATH` and `MONGODB_URL` naming a fresh database, and
checks the output the page shows; `internal/guide` documents the markers. Each
guide starts with no provider installed, so its install step runs
`ptah providers install mongodb`. The host has to carry the official catalog
entry for `mongodb`. Three variables choose what the step installs and how a
`mongosh` step runs:

| Variable | Value |
| --- | --- |
| `PTAH_GUIDE_TEST_INSTALL_VERSION` | the release to install; alone, the step downloads it from GitHub |
| `PTAH_GUIDE_TEST_INSTALL_BASE` | a mirror of GitHub's release download layout holding that version, passed as `--download-base-url` |
| `PTAH_GUIDE_TEST_MONGOSH` | the command that runs `mongosh`, such as `docker run --rm --network host --entrypoint mongosh mongo:9.0`; a guide with a `mongosh` step fails without it |

Without the first two, the test packs the provider it builds as a release of
version `0.0.0-guide` and serves it itself, so the guides run before any
release exists. `TestHostCommandCounts` counts the MongoDB commands each
workflow sends, for [MongoDB commands per workflow](docs/performance.md).

The integration tests that need no server run with `-run OfflineSubprocess`.
`PTAH_MONGODB_PROVIDER_BIN` names a prebuilt provider for the integration
tests; without it they build one.

## Releases

A tag that starts with `v` runs `.github/workflows/release.yml`, which
publishes a GitHub release through GoReleaser (`.goreleaser.yaml`). Each
release carries one archive per platform, the SPDX SBOM of each archive,
`checksums.txt`, `release-lines.json`, and `ptah-provider.json`, which a host
reads to choose the newest release whose minimum provider contract it meets:

```text
ptah-plugin-mongodb_<version>_<os>_<arch>.tar.gz   (.zip on Windows)
ptah-plugin-mongodb_<version>_<os>_<arch>.tar.gz.sbom.json
checksums.txt
release-lines.json
ptah-provider.json
```

`<version>` is the tag without the leading `v`. The platforms are linux,
darwin and windows on amd64 and arm64. The binaries are built with
`CGO_ENABLED=0` and `-trimpath`. Every file `checksums.txt` lists has a build
provenance attestation, which `gh attestation verify <file> --repo
stokaro/ptah-mongodb-plugin` checks.

The workflow tests a release with the newest published Ptah that speaks the
provider contract this provider needs, and fails when no Ptah release does,
since no released Ptah could install it then. Before it publishes, that Ptah
installs the archives GoReleaser built from the tagged commit, served from a
mirror of GitHub's release download layout through
`ptah providers install --download-base-url`, runs a schema apply, and
follows every guide of `docs/`, against MongoDB 8.0 and 9.0. After the
publish, it installs the release from GitHub into an empty cache on Linux,
macOS and Windows on amd64 and arm64 and starts the provider with
`ptah providers check`, and follows the guides again with the release from
GitHub. A pull request that changes the release configuration runs the same
gate before publishing when a qualifying Ptah release exists.

## License

MIT. See `LICENSE`.
