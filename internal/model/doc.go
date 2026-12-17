// Package model defines the provider's own object kinds for MongoDB: a
// collection, a view and an index. It says how each is addressed, what its
// provider payload holds, which declarations it accepts, and how a value is
// projected for comparison.
//
// A collection owns its options, among them its validator, validation level
// and validation action. A view and an index are addressed on their own, so a
// declaration can name one without restating its collection. Database,
// collection and index names stay separate reference parts and are compared
// exactly: a name is never split on a dot and never folded to lower case.
//
// The payload of every kind is one BSON document (see package codec). The
// comparison projection is a separate, versioned document: it applies only
// the equivalences MongoDB itself guarantees, such as an absent validation
// level meaning strict, and keeps everything else exactly as written.
package model
