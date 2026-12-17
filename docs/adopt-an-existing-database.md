---
title: Adopt an existing MongoDB database
description: Take an inventory of a MongoDB database with ptah schema inspect, export it to HCL, and bring only the collections and indexes you choose under Ptah's management.
type: how-to
sourceMode: source-neutral
audience:
  - database-engineer
  - schema-author
readerQuestion: "How do I start managing some collections of an existing MongoDB database with Ptah without touching the rest?"
goal: "Export a database's inventory, declare the subset Ptah manages, and confirm that the plan changes nothing outside it."
sourceOfTruth:
  - integration/host_guides_e2e_test.go
  - internal/inspect
  - internal/reverse
  - internal/compare
  - stokaro/ptah#4205
generated: false
searchAliases:
  - "MongoDB schema inventory"
  - "ptah schema inspect MongoDB"
  - "MongoDB export HCL"
  - "renamed_from"
overlaps: []
disposition: keep
sidebar:
  order: 4
---

# Adopt an existing MongoDB database

A database that has run for a while holds collections, views and indexes that
other tools or teams own. Ptah manages only the objects your schema declares:
a collection or a view you leave out is left alone, and so is an index you
leave out, unless you hand Ptah every index of its collection. So adoption is
a choice per object. This page takes an inventory, declares a subset, checks
that the plan touches nothing else, and renames a collection it manages. CI
runs every command and file on this page.

## Prerequisites

- The provider is installed:

  <!-- guide: install -->
  ```console
  ptah providers install mongodb
  ```

- `MONGODB_URL` names the database. Inspection needs the `read` role; applying
  needs `readWrite` and `dbAdmin`, as
  [Grant the privileges a workflow needs](usage.md#grant-the-privileges-a-workflow-needs)
  lists.

## Starting state

To follow along on a scratch database, create what an application has built
over time in `mongosh`:

<!-- guide: mongosh -->
```javascript
db.createCollection("customers", {validator: {$jsonSchema: {bsonType: "object", required: ["email"]}}})
db.orders.createIndex({customer: 1}, {name: "customer_1"})
db.orders.createIndex({status: 1}, {name: "legacy_status_1"})
db.createCollection("audit")
db.createView("big_orders", "orders", [{$match: {total: {$gte: 100}}}]).ok
```

## Take the inventory

`ptah schema inspect` reads every collection, view and index of the target
database and writes them as HCL. Save the export to a file:

<!-- guide: run -->
```console
ptah schema inspect --db-url "$MONGODB_URL" > inventory.hcl
grep '^mongodb_' inventory.hcl
```

Expected output on standard output:

<!-- guide: stdout -->
```text
mongodb_collection "audit" {
mongodb_collection "customers" {
mongodb_collection "orders" {
mongodb_index "customer_1" {
mongodb_index "legacy_status_1" {
mongodb_view "big_orders" {
```

The export writes each document as canonical Extended JSON, so every number
keeps its BSON type. Reading the export back as a schema declares exactly
what the inspection read. What no block can declare, such as the `_id` index
of each collection, is left out, and Ptah says on standard error how many
such details it left out.
[Export a database to HCL](declarations.md#export-a-database-to-hcl) lists
them.

## Declare the subset you manage

This team owns `customers` and `orders`, and every index of `orders`. Another
team owns `audit` and the `big_orders` view. Copy the blocks you own from
`inventory.hcl` into `schema.hcl`, and leave `legacy_status_1` out, because
nothing uses it:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "customers" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"]}}
  EOT
}

mongodb_collection "orders" {
  indexes = "all"
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}
```

`indexes = "all"` hands Ptah every index of `orders`, so an index the schema
does not declare there is dropped. Without it, Ptah would leave
`legacy_status_1` alone.

## Check the plan

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Planned schema changes:
legacy_status_1
```

The plan drops `legacy_status_1` and nothing else: `audit` and `big_orders`
are not in the schema, so they are not Ptah's. Apply it:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

## Rename a collection you manage

A collection that changes its name keeps its documents and indexes when it is
renamed rather than dropped and created. Declare the new name and the name it
had. Save `schema.hcl`:

<!-- guide: file schema.hcl -->
```hcl
mongodb_collection "clients" {
  renamed_from = "customers"
  validator    = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["email"]}}
  EOT
}

mongodb_collection "orders" {
  indexes = "all"
}

mongodb_index "customer_1" {
  collection = "orders"

  key {
    path = "customer"
    kind = "ascending"
  }
}
```

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --auto-approve
```

Once every environment has run the rename, remove `renamed_from`.

## Verify

The schema is synced, and the objects other teams own are still there:

<!-- guide: run -->
```console
ptah schema apply --db-url "$MONGODB_URL" --schema-file schema.hcl --tx-mode none --dry-run
```

Expected output on standard output:

<!-- guide: stdout -->
```text
Schema is synced, no changes to be made.
```

<!-- guide: mongosh -->
```javascript
db.getCollectionNames().filter(n => !n.startsWith("system.")).sort().join(",")
```

Expected output on standard output:

<!-- guide: stdout -->
```text
audit,big_orders,clients,orders
```

To stop managing an object, remove its block. To remove an object from the
database, keep its block and mark it `absent = true`, as
[Change MongoDB indexes safely](index-changes.md#hide-an-index-before-you-drop-it)
does for an index.

## Next steps

- [Declaring MongoDB objects](declarations.md) lists every block and
  attribute, and how HCL carries BSON types.
- [Write a first MongoDB migration](first-migration.md) records the next
  change as a versioned file.
