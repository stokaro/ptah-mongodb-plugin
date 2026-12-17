---
title: Declaring MongoDB objects
description: The HCL blocks that declare MongoDB collections, indexes and views, every attribute they take, which objects a schema owns and how it drops or renames one, why documents are canonical Extended JSON, how a schema binds to the target database, and what an export writes.
type: reference
sourceMode: source-neutral
audience:
  - schema-author
  - database-engineer
readerQuestion: "Which HCL blocks and attributes declare MongoDB collections, indexes and views, and how does the provider read them?"
goal: "Declare a MongoDB schema the provider accepts, compares without false drift and plans, and read an exported one."
sourceOfTruth:
  - internal/hclsource
  - internal/model
  - internal/codec
  - internal/compare
  - internal/backend/workflow.go
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "mongodb_collection"
  - "renamed_from"
  - "mongodb_index"
  - "mongodb_view"
  - "MongoDB validator HCL"
  - "canonical Extended JSON"
overlaps: []
disposition: keep
sidebar:
  order: 2
---

# Declaring MongoDB objects

A MongoDB schema is an HCL file of `mongodb_collection`, `mongodb_index` and
`mongodb_view` blocks. Ptah evaluates the HCL and hands the provider the
blocks it claims, with their positions. The provider turns each block into the
document MongoDB's `create` or `createIndexes` command takes, and refuses a
block it cannot read at its position in the file. Ptah's
[HCL schema page](https://docs.ptah.run/edge/schema/hcl/) covers the language,
variables and the other blocks a file may hold.

```hcl
mongodb_collection "users" {
  validator         = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"],
      "properties": {"email": {"bsonType": "string"}, "age": {"bsonType": "int", "minimum": {"$numberInt": "0"}}}}}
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

## Names

A block's label is the object's name. A second label joins the first with a
dot, because a collection name may hold one: `mongodb_collection "audit"
"events"` declares the collection `audit.events`, and so does
`mongodb_collection "audit.events"`. Names are exact. Case is significant, and
a dot is part of the name, never a separator between a database and a
collection. A block names no database: [the address does](#the-target-database).

The provider refuses, at the block:

- a name MongoDB manages: a `system.*` collection, a time-series bucket
  collection, or a Queryable Encryption state collection (`enxcol_.*`);
- `ptah.history`, `ptah.locks` and `ptah.checkpoints`, which hold the
  provider's migration state;
- a collection and a view of the same name, and one object declared twice;
- a collection or view name MongoDB refuses: empty, holding `$` or a NUL byte,
  or starting with a dot;
- an index name MongoDB refuses: empty, `*`, or holding a NUL byte.

## Collections

`mongodb_collection` declares a collection and the options its `create`
command takes.

| Attribute | Value | Sets |
| --- | --- | --- |
| `validator` | Extended JSON document | `validator`; a `$jsonSchema` document, query operators, or both |
| `validation_level` | `off`, `moderate`, `strict` or `constraint` | `validationLevel`; `strict` when absent |
| `validation_action` | `warn`, `error` or `errorAndLog` | `validationAction`; `error` when absent |
| `capped` | boolean | `capped`; `true` needs `size` |
| `size` | number, 1 to 999999999999999 | the size of a capped collection, in bytes |
| `max` | number, 1 to 2147483647 | the most documents a capped collection keeps |
| `expire_after_seconds` | number, 0 to 2147483647 | `expireAfterSeconds` of a clustered or time-series collection |
| `change_stream_pre_and_post_images` | boolean | whether change streams can read each change's pre- and post-images |
| `storage_engine` | Extended JSON document | `storageEngine` |
| `index_option_defaults` | Extended JSON document | `indexOptionDefaults` |
| `indexes` | `declared` or `all` | which indexes of the collection the schema owns; `declared` when absent; see [What a schema owns](#what-a-schema-owns) |
| `renamed_from` | string | the collection this one is renamed from; see [Rename a collection](#rename-a-collection) |
| `absent` | boolean | `true` declares that the collection must not exist |

`size` or `max` without `capped = true` is refused.
`change_stream_pre_and_post_images` sets `changeStreamPreAndPostImages` to
`{enabled: <value>}`. `constraint` and
`errorAndLog` exist on MongoDB 9.0 only; a plan that sets either checks the
server's version and feature compatibility version before it sends anything.
`validation_level = "constraint"` with `validation_action = "warn"` is
refused, because MongoDB 9.0 refuses the pair.

A collection takes at most one of each child block:

| Child block | Attributes |
| --- | --- |
| `collation` | see [Collation](#collation) |
| `clustered_index` | `name`, optional; the clustered index is `{_id: 1}`, unique, and named `_id_` when `name` is absent |
| `timeseries` | `time_field`, required; `meta_field`; `granularity`; `bucket_max_span_seconds` and `bucket_rounding_seconds`, numbers from 1 to 2147483647 |

A `clustered_index` block makes a clustered collection, and a `timeseries`
block a time-series collection. A time-series collection without a
granularity or bucket spans gets `granularity = "seconds"` and the span MongoDB
derives from it. A collection's shape, standard, capped, clustered or
time-series, is fixed once it exists:
[What the MongoDB provider refuses](limitations.md) lists the changes the
provider does not plan.

The provider does not model every option MongoDB's `create` takes. A
collection's UUID is what the server assigns, so no declaration carries one.
`viewOn` and `pipeline` belong to a view, `encryptedFields` to a Queryable
Encryption collection, which the provider does not model and an inspection
leaves undescribed, and
`prepareConstraintValidationLevel` to a step the plan takes on its way to
`constraint`. None of them has an attribute.

## Indexes

`mongodb_index` declares an index on a collection. The label is the index
name, and `collection` names the collection.

| Attribute | Value | Sets |
| --- | --- | --- |
| `collection` | string, required | the collection the index belongs to |
| `unique` | boolean | `unique` |
| `sparse` | boolean | `sparse` |
| `hidden` | boolean | `hidden`; a hidden index still enforces uniqueness and its TTL |
| `partial_filter` | Extended JSON document | `partialFilterExpression` |
| `ttl_seconds` | number, 0 to 2147483647 | `expireAfterSeconds`; 0 expires a document at the date it holds |
| `wildcard_projection` | Extended JSON document | `wildcardProjection` |
| `weights` | Extended JSON document | `weights` of a text index |
| `default_language` | string | `default_language` of a text index; `english` when absent |
| `language_override` | string | `language_override` of a text index; `language` when absent |
| `absent` | boolean | `true` declares that the index must not exist |

`unique = false`, `sparse = false` and `hidden = false` mean the same as an
absent attribute. A `collation` child block sets the index collation. Without
one, the index takes its collection's default collation, as MongoDB does.

### Index keys

An index declares its key with `key` blocks, one per field, in order. The
order of the blocks is the order of the key pattern, and the key pattern
decides what the index serves. Keys are blocks rather than a map because an
HCL map has no order.

Each `key` block takes a `path` and a `kind`:

| `kind` | Key value | Path |
| --- | --- | --- |
| `ascending` | `1` | any path |
| `descending` | `-1` | any path |
| `hashed` | `"hashed"` | not a wildcard path |
| `text` | `"text"` | not a wildcard path |
| `2dsphere` | `"2dsphere"` | not a wildcard path |
| `2d` | `"2d"` | not a wildcard path |
| `wildcard` | `1` | `$**`, or a path that ends with `.$**` |

A wildcard path takes `wildcard`, `ascending` or `descending`. A path keyed
twice in one index is refused. A text index declares each text field as a key
of kind `text`; the provider compares it with the `_fts` key the server stores.

```hcl
mongodb_index "orders_by_customer" {
  collection = "orders"

  key {
    path = "customerId"
    kind = "ascending"
  }
  key {
    path = "createdAt"
    kind = "descending"
  }
}

mongodb_index "sessions_ttl" {
  collection  = "sessions"
  ttl_seconds = 3600

  key {
    path = "lastSeen"
    kind = "ascending"
  }
}
```

MongoDB refuses some combinations the blocks can spell: a unique hashed index,
and a TTL on a compound key. The provider passes such a declaration to the
plan, and MongoDB refuses the command when it runs, with nothing changed. So
does `expire_after_seconds` on a collection that is neither clustered nor
time-series.

## Views

`mongodb_view` declares a standard view.

| Attribute | Value | Sets |
| --- | --- | --- |
| `view_on` | string, required | the collection or view the view reads |
| `pipeline` | Extended JSON array | the aggregation pipeline, in stage order; `[]` when absent |
| `absent` | boolean | `true` declares that the view must not exist |

A `collation` child block sets the view's collation. A view does not inherit
its source's collation: a view without a `collation` block has none.

The provider reads what a view depends on from `view_on` and from the
pipeline's `$lookup`, `$graphLookup`, `$unionWith` and `$facet` stages, nested
pipelines included, so a plan creates a source before the view and refuses to
drop what a declared view reads. `$out` and `$merge` at any depth are refused:
writing documents belongs to an authored data operation, not to a view. A
stage the provider does not know, or a `$lookup` that names another database,
leaves the view's dependencies unknown, and a plan then refuses every drop
while that view is declared.

## Collation

A `collation` block takes these attributes, in the names MongoDB's collation
document uses:

| Attribute | Value |
| --- | --- |
| `locale` | string, required; `simple` means binary comparison |
| `case_level` | boolean |
| `case_first` | `upper`, `lower` or `off` |
| `strength` | number, 1 to 5 |
| `numeric_ordering` | boolean |
| `alternate` | `non-ignorable` or `shifted` |
| `max_variable` | `punct` or `space` |
| `normalization` | boolean |
| `backwards` | boolean |

The server fills in every attribute a locale implies and adds the ICU
`version`. The comparison applies the same defaults to both sides, so a
declaration that names the locale alone does not read as drift. A declaration
cannot set `version`: it is the ICU version the server reports.

## Documents are canonical Extended JSON

A validator, a filter, a projection, weights, the storage engine options, the
index option defaults and a pipeline are BSON documents or arrays. A block
carries each one as a string of canonical Extended JSON v2, best written as a
heredoc. The provider parses the text itself:

- a number names its BSON type: `{"$numberInt": "18"}`, `{"$numberLong":
  "18"}`, `{"$numberDouble": "18.0"}` or `{"$numberDecimal": "18"}`;
- a date is `{"$date": {"$numberLong": "<milliseconds>"}}`;
- keys keep the order they are written in, at every depth;
- `null` and an absent key stay different.

These rules exist because the HCL and JSON value models lose what MongoDB
distinguishes. An HCL object is a map, so it loses key order, which a
pipeline stage, a sort and a compound key depend on. An HCL or relaxed JSON
number does not say whether it is an `int`, a `long`, a `double` or a
`decimal`, and a `$jsonSchema` `bsonType` check or an equality filter tells
them apart. So the provider takes no generic HCL map for a document, and it
refuses relaxed Extended JSON:

| Refused | Why |
| --- | --- |
| a bare number, such as `18` | it does not say which BSON type the author meant |
| `{"$date": "2026-01-01T00:00:00Z"}` | the relaxed date spelling; write the milliseconds as `$numberLong` |
| the legacy `{"$binary": "...", "$type": "..."}` | write `{"$binary": {"base64": "...", "subType": "..."}}` |
| a key repeated in one document | which of the values counts is not defined |
| `undefined`, DBPointer, symbol, JavaScript code with scope | MongoDB deprecated these types |
| a document over 16 MiB, or nested deeper than 200 levels | MongoDB refuses it |

The bare numbers the specification itself writes stay: the `t` and `i` of a
`$timestamp`, and the value of `$minKey` and `$maxKey`. `$uuid` is accepted as
the input spelling of a binary value of subtype 4. Strings, booleans, `null`,
arrays and objects are written as JSON writes them.

### No `file()` in a schema file

An HCL schema file has no `file()` function, so a validator cannot be read from
a separate JSON file. The functions a schema file may call are the set the
Atlas community binary offers in a schema file, which Ptah mirrors so that a
file reads the same under `ptah` and `ptah-compat`. `file()` is part of
`atlas.hcl`, the project file, not of a schema. Write the document inline in a
heredoc, or generate the schema file from your own sources before Ptah reads
it.

## What a schema owns

A schema manages the objects it declares, and nothing else unless it says so.
A collection, view or index that the server holds and no block names is left
alone: a plan never changes or drops it, and the comparison does not report
it. A schema can therefore declare part of a database whose other collections
an application or another tool manages.

A drop needs a statement of its own:

- `absent = true` on a `mongodb_collection`, `mongodb_view` or `mongodb_index`
  block declares that the object must not exist. A plan drops it when the
  server holds it, and does nothing when it does not. Dropping a collection
  drops its indexes too. The block takes no other attribute, except
  `collection` on an index, and no child block; the provider refuses one at
  its position.
- `indexes = "all"` on a `mongodb_collection` makes the schema own every index
  of the collection: a plan drops an index the server holds and no block
  declares. With the default, `indexes = "declared"`, the schema manages the
  indexes it declares and leaves the others alone. A time-series collection
  takes no `indexes`, because the provider does not manage its indexes.

```hcl
mongodb_collection "sessions" {
  absent = true
}

mongodb_index "email_1" {
  collection = "users"
  absent     = true
}

mongodb_collection "orders" {
  indexes = "all"
}
```

A drop carries the effect of what it removes, and Ptah's plan policy decides
whether it runs. Dropping a collection, a unique index or a TTL index is
destructive; dropping another index or a view is behavioral.
[Migrations on MongoDB](migrations.md#planned-operations) lists every effect.

No declaration drops the `_id` index or a clustered index, which come with
their collection, or an Atlas Search or Vector Search index: `listIndexes`
does not report those, and the provider never sends `dropSearchIndex`. An
object the inspection does not describe is never dropped either. A plan
reports one declared absent as undecided, with the reason; a collection with
Queryable Encryption is one.

### Rename a collection

`renamed_from` on a `mongodb_collection` names the collection it is renamed
from, in the same database:

```hcl
mongodb_collection "customers" {
  renamed_from = "users"
}
```

When the server holds `users` and not `customers`, the plan renames `users`
with `renameCollection` and `dropTarget: false`, then makes the changes the
declaration asks of the renamed collection. The collection keeps its
documents, its indexes and its UUID, and its indexes compare under the new
name. Once the server holds `customers`, the declaration compares as any
other, so a second plan is empty whether `renamed_from` stays or goes. When
the server holds neither name, the plan creates `customers`.

The provider refuses, at the attribute, a name with a dot, since a rename stays
in the target database, a name MongoDB or the provider owns, and
`renamed_from` on a time-series collection. The comparison is undecided, and
plans nothing for the collection, when the server holds both names or holds
the source as a view, when the schema also declares the source, present or
absent, or when the inspection did not describe the source or its indexes.

## The target database

The provider resolves the target database from the address without
connecting: it is the path of the connection string, as
[Using the MongoDB provider with Ptah](usage.md) describes. Every declared
collection, view and index binds to that database, and so do the names a
view's `view_on` and pipeline read. A schema therefore moves between databases
unchanged: the same file plans `app` through `mongodb://host:27017/app` and
`app_staging` through `mongodb://host:27017/app_staging`. Decoding a schema
and planning against it need no credentials.

## How a declaration compares

A declared object is compared with the inspected one after the defaults the
server writes are applied to both sides:

- an absent validator, validation level and action;
- `capped = false`, `unique = false`, `sparse = false` and `hidden = false`;
- the collation the server expands from a locale, and the collation an index
  inherits from its collection;
- the index version and the generated text and 2dsphere index versions;
- the clustered index's version and default name;
- the time-series granularity and the span the server derives from it;
- the integer type of a size, a limit or a TTL.

A TTL of 0 is kept: it expires each document at the date it holds, which is not
the same as no TTL. Each difference becomes a create, drop, modify or replace
change, or an undecided entry with its reason. The `_id` index and a
clustered index are never dropped on their own, and the indexes of a
time-series collection are never changed.

## Export a database to HCL

`ptah schema inspect` writes the inspected database as HCL by default:

```console
ptah schema inspect --db-url mongodb://localhost:27017/app
```

The export writes collections, then indexes, then views, in the blocks this
page describes, with documents as indented canonical Extended JSON. Reading the
export back declares the objects the inspection read, and owns no other: it
writes no `absent` block, no `indexes = "all"` and no `renamed_from`. The
export leaves out what a declaration does not own: a collection's UUID, the ICU version of a collation, an index's version
fields, a pending `prepareUnique` or constraint preparation, and the bucket
span the server derives from a granularity. It writes a stored text index key
as the fields it indexes. A preparation that an unfinished staged change left
behind is therefore the one difference a plan against the export finds, and
the plan clears it.

What no block declares is reported as a loss and not written:

- the `_id` index, which comes with its collection;
- a clustered index, which the collection's `clustered_index` block declares;
- the indexes of a time-series collection, which the provider does not manage;
- an option no attribute holds, such as the `bits` of a `2d` index.

An index on a collection that has a default collation, read without a
collation of its own, is exported with `collation { locale = "simple" }`, which
is what MongoDB built it with.
