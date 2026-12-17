---
title: Change MongoDB indexes safely
description: The risks of each index change on MongoDB, a unique index on documents that share a key, a TTL index that deletes documents, a replacement that leaves a gap, and hiding an index before you drop it.
type: how-to
sourceMode: source-neutral
audience:
  - database-engineer
  - schema-author
readerQuestion: "What can go wrong when Ptah changes a MongoDB index, and how do I make the change safely?"
goal: "Plan and apply index changes on MongoDB knowing which ones fail on existing documents, delete documents, or leave a collection without an index for a moment."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/plan
  - internal/compare
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB unique index duplicates"
  - "MongoDB TTL index"
  - "MongoDB hidden index"
  - "prepareUnique"
overlaps: []
disposition: keep
sidebar:
  order: 7
---

# Change MongoDB indexes safely

An index change on MongoDB has effects beyond the index. A unique index
refuses documents that share a key, and its build fails when some already do.
A TTL index deletes documents. An index whose key pattern changes is dropped
and built again, and for a moment the collection has neither. Ptah rates each
change in the plan, so read the rating before you apply. CI runs every
command and file on this page.

## Prerequisites

- The provider is installed:

  <!-- guide: install -->
  ```console
  ptah providers install mongodb
  ```

- `MONGODB_URL` names a scratch database, and its login may change
  collections and indexes and write documents there.

## Starting state

An `orders` collection with an index on the customer. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}
```

Apply it, and insert some orders in `mongosh`. Two of them share an order
number by mistake:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

<!-- guide: mongosh -->
```javascript
db.orders.insertMany([
  {_id: 1, number: "A-100", customer: "ada", placedAt: new Date()},
  {_id: 2, number: "A-101", customer: "grace", placedAt: new Date()},
  {_id: 3, number: "A-101", customer: "linus", placedAt: new Date()}
]).acknowledged
```

## A unique index fails on duplicates

Declare a unique index on the order number. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}
```

The plan rates it a warning, because the build reads every document:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
number_1: a unique index refuses duplicate writes, and its build fails on duplicates (warning)
```

Apply it. The server refuses the build, and nothing changes:

<!-- guide: run -->
```console exits=2
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Expected output on standard error:

<!-- guide: stderr -->
```text
NOT_APPLIED (0 units confirmed applied): createIndex of index "number_1" on collection "orders": the server refused the command (DuplicateKey, 11000)
```

`NOT_APPLIED` means the server refused the command and nothing changed, so
the fix needs no undoing.

Find the documents that share a key:

<!-- guide: mongosh -->
```javascript
db.orders.aggregate([
  {$group: {_id: "$number", count: {$sum: 1}}},
  {$match: {count: {$gt: 1}}}
]).toArray().map(d => d._id).join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
A-101
```

Fix the data, which is a decision only you can make. Here the third order
gets a number of its own:

<!-- guide: mongosh -->
```javascript
db.orders.updateOne({_id: 3}, {$set: {number: "A-102"}}).modifiedCount
```

Apply again:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Schema apply completed successfully.
```

An index that exists and becomes unique is converted in two steps instead:
`prepareUnique`, which refuses new duplicates, then `unique`. When documents
share a key, the second step fails and the index stays prepared until you
resolve them. [Migrations on MongoDB](migrations.md#planned-operations) lists
the steps.

## A TTL index deletes documents

A TTL index deletes each document once its date is older than the TTL.
Restoring the TTL later does not bring the documents back, so Ptah rates a
new or shorter TTL destructive. Declare one on `placedAt`. Save
`schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}

mongodb_index "placed_ttl" {
  collection  = "orders"
  ttl_seconds = 31536000

  key {
    path = "placedAt"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
placed_ttl: a TTL index deletes the documents it expires, existing ones included (destructive)
```

Without `--auto-approve`, Ptah prints the plan's rating and asks before it
applies a destructive plan. This guide does not apply the TTL.

## Change an index's key

MongoDB cannot change an index's key pattern in place, so Ptah replaces the
index: it drops it and builds it again under the same name. Give `customer_1`
a second key to see the plan. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
  key {
    path = "placedAt"
    kind = "descending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
customer_1: drops the index to build it again: queries have neither index until the build ends (warning)
customer_1: builds an index; the build uses disk and competes with the workload (safe)
```

Between the drop and the end of the build, a query that used the index scans
the collection. The drop of a unique index is rated destructive, because the
collection accepts duplicates until the build ends. This guide does not apply
the replacement.

To keep an index serving queries throughout, build the new index under
another name beside the old one instead. Both serve
queries while the new one builds. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}

mongodb_index "customer_placed_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
  key {
    path = "placedAt"
    kind = "descending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

The old index is now redundant. Retire it in the next two steps.

## Hide an index before you drop it

A dropped index takes a full build to bring back. Hide it first: MongoDB keeps
maintaining a hidden index, but no query uses it, so you can watch the
workload without it and unhide it at once. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"
  hidden     = true

  key {
    path = "customer"
    kind = "ascending"
  }
}

mongodb_index "customer_placed_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
  key {
    path = "placedAt"
    kind = "descending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Expected output on standard output:

<!-- guide: stdout -->
```text
customer_1: changes how the index serves queries or refuses writes (warning)
Schema apply completed successfully.
```

The hide is one `collMod`. A hidden unique index still refuses duplicates,
and a hidden TTL index still deletes documents.

When the workload is fine without it, drop the index. Ptah manages only what
the schema declares, so leaving the block out would leave the index alone;
mark it `absent` instead. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "orders" {
}

mongodb_index "customer_1" {
  collection = "orders"
  absent     = true
}

mongodb_index "customer_placed_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
  key {
    path = "placedAt"
    kind = "descending"
  }
}

mongodb_index "number_1" {
  collection = "orders"
  unique     = true

  key {
    path = "number"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

## Verify

List the indexes in `mongosh`:

<!-- guide: mongosh -->
```javascript
db.orders.getIndexes().map(i => i.name).join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
_id_,number_1,customer_placed_1
```

## Next steps

- [What the MongoDB provider refuses](limitations.md) lists the index changes
  MongoDB refuses and the ones the provider does not plan.
- [Declaring MongoDB objects](declarations.md#indexes) lists every index
  attribute and key kind.
