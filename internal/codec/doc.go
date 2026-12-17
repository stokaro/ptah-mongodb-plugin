// Package codec reads and writes the BSON documents the MongoDB provider
// carries: authored and displayed documents in canonical Extended JSON v2, and
// the exact BSON bytes inside a provider payload.
//
// Both directions keep what BSON distinguishes and JSON does not: key order,
// a missing key against a null value, int32, int64, double and Decimal128,
// dates against timestamps, ObjectId, the binary subtype, regular expressions
// and nesting. A document is refused rather than repaired when it repeats a
// key, exceeds the size or nesting limits, uses a relaxed number where the
// canonical form names its type, or carries a deprecated BSON type.
//
// Comparison projections are not part of this interchange format. The model
// package defines them, normalizing only proven equivalents, and versions
// each by the name of its canonical format.
package codec
