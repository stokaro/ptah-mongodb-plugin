---
title: What the MongoDB provider refuses
description: The disposition of each MongoDB feature area, the changes MongoDB refuses and the changes this provider does not plan, the servers it does not change, and the support level of each MongoDB release line.
type: reference
audience:
  - database-engineer
  - schema-author
readerQuestion: "Which MongoDB objects, changes and servers does the provider refuse or not cover, and why?"
goal: "Tell before planning whether a MongoDB schema, change or server is one the provider supports, and what to do instead."
sourceOfTruth:
  - internal/compare
  - internal/plan
  - internal/model
  - internal/apply
  - internal/inspect
  - internal/connect/mutate.go
  - internal/backend/description.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB limitations"
  - "MongoDB sharding"
  - "MongoDB Search indexes"
  - "DocumentDB"
  - "FerretDB"
overlaps: []
disposition: keep
sidebar:
  order: 5
---

# What the MongoDB provider refuses

Before you plan a MongoDB change, check here whether MongoDB can make it,
whether this provider plans it, and whether your server is one the provider
changes. A comparison reports a change it does not plan as undecided, with the
reason, and plans nothing for that object. A refusal names the object and the
reason, and comes before any command is sent unless a row says otherwise.

## Dispositions

Each row on this page carries one of these dispositions. They are different
answers, and a fix for one does not fix another:

| Disposition | Means |
| --- | --- |
| supported | the provider inspects, declares, compares, plans and runs it, and its tests run it on every certified line |
| refused by MongoDB | the server has no command that makes the change, or refuses the one there is |
| not implemented by this provider | MongoDB can do it, and this provider does not model or plan it |
| unavailable on this server or topology | the provider supports it, and the server's version, feature compatibility version, topology or product rules it out |
| permission denied | the login lacks a privilege the command needs; it says nothing about whether the feature exists |
| unverified | the provider does not refuse it, and no test runs it |

## Support by server line

The provider declares MongoDB 8.0 and 9.0, each certified on the official
`mongo:8.0` and `mongo:9.0` images. Its live tests run every line as a
standalone server that enforces authentication and as a single-node replica
set.

| Server | Disposition |
| --- | --- |
| MongoDB 8.0, standalone or replica set | supported |
| MongoDB 9.0, standalone or replica set | supported |
| `validationLevel` `constraint` and `validationAction` `errorAndLog` | supported on 9.0 with feature compatibility version 9.0; unavailable on this server or topology on 8.0, and on 9.0 at a lower feature compatibility version |
| A replica set of several members, and failover during a run | unverified; no test fails a primary over |
| MongoDB 7.0 and older, and lines newer than 9.0 | unverified |
| MongoDB Atlas clusters | unverified |

An operation that sets `constraint` or `errorAndLog`, or prepares the
`constraint` level, carries a 9.0 precondition. Execution reads the server's
version and feature compatibility version before the first command, and
refuses the batch with nothing sent when either is older than 9.0. The reason
says which: the operation is unavailable on this server, or at this server's
feature compatibility version. The live tests run each line with its feature
compatibility version one line lower and check the refusal.

## Servers the provider does not change

Before the first command of a batch, the provider identifies the server with
`hello` and `buildInfo`. It changes nothing on the servers below, prepares no
history and takes no lock there. A server it cannot identify is refused too.

| Server | Changes | Inspection |
| --- | --- | --- |
| `mongos` | unavailable on this server or topology | unverified |
| a member of a shard's or of the config servers' replica set | unavailable on this server or topology | unverified |
| FerretDB, told apart by a `ferretdb` field in `buildInfo` | unavailable on this server or topology | unverified |
| Amazon DocumentDB and Azure Cosmos DB, told apart by the host names of the address alone | unavailable on this server or topology | unverified |

A shard or config server member is told apart by its `hello` reply, which
carries `isImplicitDefaultMajorityWC` on a `mongod` started with `--shardsvr`
or `--configsvr`, on 8.0 and 9.0. Products that speak the MongoDB protocol on
another engine are not certified by that compatibility, so the provider changes
none of them.

Amazon DocumentDB and Azure Cosmos DB are recognized by the host name suffixes
the MongoDB drivers list, and by nothing else: neither product documents a
`hello` or `buildInfo` field that names it, and no test of this provider
reaches either. An address that reaches one of them under another name, through
an SSH tunnel, a private endpoint or a CNAME, passes the check, and the provider
then treats the server as MongoDB. Do not point the provider at either
product.

## Feature areas

The areas below are outside what the provider manages, or managed only in part.
An area the provider does not model never blocks an unrelated change, but it
does block a change whose result depends on it.

| Area | Disposition | What the provider does |
| --- | --- | --- |
| Capped collections | supported | declares, creates and inspects them; changes `size` and `max` in place |
| Clustered collections | supported | declares, creates and inspects them; the clustered index is the collection's option, never an index of its own |
| Time-series collections | supported for create and inspect; not implemented by this provider for changes | creates them; never changes their options or indexes |
| Atlas Search and Vector Search indexes | not implemented by this provider | `listIndexes` does not report them and the provider does not run `$listSearchIndexes`, so an inspection says it does not describe the kind `search_index` rather than reporting none; no plan creates, changes or drops one, and `indexes = "all"` never removes one, since only `dropSearchIndex` does |
| Sharding: shard keys, zones, resharding, balancing | not implemented by this provider | changes nothing through `mongos` or on a shard member |
| Users and roles | not implemented by this provider | creates no login and grants nothing; the provider uses the login the address names |
| Atlas projects, clusters and backup policies | not implemented by this provider | manages no cloud resource |
| Queryable Encryption | not implemented by this provider | refuses `encryptedFields` in a declaration; an inspection reports a collection with `encryptedFields` as one it does not describe, so no plan changes or drops it and an export does not write it; never manages the `enxcol_.*` state collections |
| Client-side field level encryption and key vaults | not implemented by this provider | opens no auto-encrypting client |
| Change stream pre- and post-images | supported | the `change_stream_pre_and_post_images` collection setting |
| Change stream consumers and CDC | not implemented by this provider | a schema difference creates no consumer; an application owns them |
| Collection rename | supported | `renamed_from` renames a collection in the target database with `renameCollection`; a rename to another database, of a view or of a time-series collection is refused |
| Units inside a transaction | not implemented by this provider | refuses a batch Ptah asks to run in a transaction, with nothing sent |

## Changes MongoDB refuses

The provider does not plan these, because MongoDB has no command that makes
them, or refuses the one there is, on 8.0 and on 9.0.

| Change | What to do instead |
| --- | --- |
| A collection's default collation | create a collection with the new collation and copy the documents in an authored migration |
| A view's collation | drop the view and create it again |
| `$out` or `$merge` in a view's pipeline | write the documents with an authored data operation; the provider refuses the declaration before MongoDB would |
| Views that read each other in a cycle | break the cycle; the provider refuses the plan before MongoDB would |
| The clustered index of a clustered collection | create a collection with the new clustered index and copy the documents |
| The `_id` index | nothing; it comes with its collection, and its collation is the collection's |
| An index on a view | index the collection the view reads |
| Removing a capped collection's `max` | declare the max the collection keeps; `collMod` with `cappedMax: 0` stores 2147483647 rather than removing it |
| A unique conversion over documents that share a key | resolve the duplicates, then run the migration again; the index stays prepared and refuses new duplicates meanwhile |
| A unique hashed index, a TTL on a compound key, or `expireAfterSeconds` on a standard collection | change the declaration; the command is refused when it runs, with nothing changed |

## Changes this provider does not plan

MongoDB can make these, and the provider reports each as undecided rather than
planning it. The disposition of each is not implemented by this provider.

| Change | Why the provider does not plan it |
| --- | --- |
| A collection's shape: standard, capped, clustered or time-series | `convertToCapped` rewrites the collection and the other directions need a copy; the provider never drops and creates a collection to change it |
| `expireAfterSeconds` of an existing clustered collection | the provider changes no option of a clustered collection beyond those `collMod` changes on every collection |
| A time-series collection's options, such as its granularity or `expireAfterSeconds` | time-series options are not changed |
| An index of a time-series collection | the provider does not manage them |
| `storageEngine` or `indexOptionDefaults` of an existing collection | `create` sets them once |
| An index collation that differs from the server's only in fields the declaration leaves to the locale | declare those fields explicitly |
| An index without a collation of its own, on a collection whose collation differs between the declaration and the server | the index would inherit a collation the comparison cannot settle; declare the index collation explicitly |

Some refusals are the provider's own safety rules, with nothing for MongoDB to
refuse:

- **A drop a declared view depends on.** A plan never drops a collection or a
  view while a declared view reads it, or while a declared view holds a stage
  whose reads the plan cannot know, such as a `$lookup` into another database.
- **An index on a collection the plan cannot see.** `createIndexes` would
  create the collection implicitly, so an index on a collection that is
  neither on the server nor created by the plan is refused.
- **A drop the schema does not state.** An object no block names is left
  alone; only `absent = true` and `indexes = "all"` drop one, as
  [Declaring MongoDB objects](declarations.md#what-a-schema-owns) describes.
- **A change on an object the inspection could not read.** Each declared
  object in an uninspected region is undecided, and nothing there is dropped.
  The cause is usually permission denied: see
  [Using the MongoDB provider with Ptah](usage.md#grant-the-privileges-a-workflow-needs).
- **A collection the server reports without a UUID.** A change to it is
  refused, because the plan could not make sure it changes the collection it
  read.
- **Raw commands, JavaScript and `$out` in data work.** A migration unit has
  no `runCommand`, and a document operation refuses `$where`, `$function`,
  `$accumulator`, JavaScript values, `$out` and `$merge`.
- **A backfill on a time-series collection.** It has no `_id` index for the
  backfill to walk.

## Objects inspection does not describe

Inspection reports these as objects it found and does not describe, with the
reason. A plan never changes or drops them:

- collections MongoDB owns: `system.*`, the time-series bucket collections,
  and the Queryable Encryption state collections `enxcol_.*`;
- a collection whose name MongoDB would refuse for a new one;
- a collection type `listCollections` reports and the provider does not read;
- a view or an index whose options the provider does not read;
- a collection with `encryptedFields`, which uses Queryable Encryption: a
  client that holds the keys owns its schema;
- a collection named `ptah.history`, `ptah.locks` or `ptah.checkpoints` that
  does not hold the provider's layout: rename it.

The indexes of a collection the inspection does not describe are not read
either, so the inspection says it does not describe them rather than that the
collection has none.

The provider's own collections, `ptah.history`, `ptah.locks` and
`ptah.checkpoints`, are reported as its reserved objects, never as drift.
