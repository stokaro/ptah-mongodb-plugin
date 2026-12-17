# MongoDB provider documentation

These pages and the repository [README](../README.md) document what MongoDB
does in Ptah: which collections, views and indexes a schema declares, which
operations a plan writes, how a migration file runs, and what the provider
refuses. Ptah's own documentation, at [docs.ptah.run](https://docs.ptah.run/edge/),
describes the commands, the source formats and the pipeline every engine
shares; its
[Configure the MongoDB provider](https://docs.ptah.run/edge/extend/providers/mongodb/)
page installs and selects this provider.

| Topic | Where |
| --- | --- |
| The refusal without the provider, installing and checking it, a first schema apply | [Get started with the MongoDB provider](getting-started.md) |
| Taking an inventory of a database and managing a subset of it | [Adopt an existing MongoDB database](adopt-an-existing-database.md) |
| A first generated migration file and an authored document operation | [Write a first MongoDB migration](first-migration.md) |
| Adding a required field to documents a collection holds, a validator rollout | [Change a field with expand, backfill and contract](expand-backfill-contract.md) |
| The risks of unique, TTL, replaced, hidden and dropped indexes | [Change MongoDB indexes safely](index-changes.md) |
| An `UNKNOWN` unit, its checkpoint, repair, the history and transactions | [Recover a stopped MongoDB migration](recover-a-stopped-migration.md) |
| Installing the provider, connection addresses, sessions, privileges, the lock and the history collections, recovery | [Using the MongoDB provider with Ptah](usage.md) |
| The HCL blocks, Extended JSON documents, index keys, what a schema owns, absent objects, renames, the target database and export | [Declaring MongoDB objects](declarations.md) |
| Planned operations and their effects, the migration file format, outcomes and down migrations | [Migrations on MongoDB](migrations.md) |
| The document operations a migration file runs, their bounds, preconditions, checkpoints and backfills | [MongoDB document operations](document-operations.md) |
| What MongoDB refuses, what the provider does not implement, and the support level of each server line | [What the MongoDB provider refuses](limitations.md) |
| The MongoDB commands each workflow sends | [MongoDB commands per workflow](performance.md) |
| Releases, platforms and the minimum contract | [Releases](../README.md#releases) |
| Building the provider and running its tests | [Build and test](../README.md#build-and-test) |

The provider's live tests run MongoDB 8.0 and 9.0, each as a standalone server
and as a single-node replica set. The guides among these pages are runnable:
each marks its commands, files and expected output with a
`<!-- guide: ... -->` comment above the block, and `TestHostGuides` follows
them against those servers, so a guide whose commands stop working fails CI.
A block a guide shows and does not run carries `illustration` after its
language. The release lines the provider declares are
published in each release's `release-lines.json`; Ptah's support matrix lists
only the engines Ptah builds in.

## How these pages reach docs.ptah.run

Every page in this folder except this README is published on docs.ptah.run
under `extend/providers/mongodb/<page>/`, beside Ptah's own pages, and
[Configure the MongoDB provider](https://docs.ptah.run/edge/extend/providers/mongodb/)
introduces them. The pages live here so that a change to the provider and a
change to its documentation are one pull request.

Ptah's documentation build imports this folder at the release of this provider
that `docs/site/scripts/data/provider-docs.json` in stokaro/ptah names. A merged
change here therefore reaches the site when Ptah declares a release that
carries it: the pull request that moves the declaration to the new release
imports its pages, records any new page's address, and adds a redirect for a
page this folder removed or renamed. Each released version of Ptah's
documentation keeps the pages of the release it declared.

A page here is written for both places:

- It starts with the frontmatter every page of the site carries: `title`,
  `description`, `type`, `audience`, `readerQuestion`, `goal`,
  `sourceOfTruth`, `generated: false`, `overlaps` and `disposition`.
  `sidebar.order` places it in the provider's part of the navigation.
- Its `# Title` heading repeats `title`, so the page reads on GitHub; the site
  renders the title from the frontmatter and drops the heading.
- It links another page of this folder by its file name, any other file of this
  repository by its relative path, and a Ptah page by its address on
  `https://docs.ptah.run/edge/`. The import turns each into an address that
  works on the site: a route of the site, or the file on GitHub at the imported
  commit. `sourceOfTruth` names paths relative to the repository root.

Ptah's
[documentation site README](https://github.com/stokaro/ptah/blob/master/docs/site/README.md#provider-documentation)
lists what the import accepts and refuses.

`.github/workflows/docs.yml` runs Ptah's documentation checks on this folder in
every pull request that changes it, from Ptah's own `provider-docs.yml`
workflow: the style, terminology and link checks, the command lines a page
publishes, and a build of the whole site with these pages in it. The checkers
stay in Ptah. To read a page on the site before a release declares it, import
this checkout into a Ptah checkout:

```console
cd docs/site
npm ci
node scripts/import-provider-docs.mjs --source mongodb=/path/to/ptah-mongodb-plugin
npm run dev
```

The import refuses an engine that `provider-docs.json` does not declare, and a
provider that has no page under `extend/providers/` in Ptah. Until Ptah
declares this provider, add a local entry for `mongodb` to that file and the
page it needs in the Ptah checkout first, and leave both uncommitted.
