package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// bookkeepingTimeout bounds a write to the checkpoint store after the
// call's context ended, so the progress of an interrupted backfill is kept.
const bookkeepingTimeout = 30 * time.Second

// reasonEarlierRun refuses a unit an earlier run left without a confirmed
// outcome.
const reasonEarlierRun = "an earlier run of this unit has no confirmed outcome, so it is not run again: check what it changed, " +
	"then delete its record from ptah.checkpoints"

// reasonNotResumable refuses a converging backfill whose earlier run found
// that its update leaves documents in its filter: resuming it would update
// them again.
const reasonNotResumable = "an earlier run of this backfill found documents its update did not take out of its filter, so it is not run again: " +
	"check what it changed, correct the unit, then delete its record from ptah.checkpoints"

// reasonRecordStays ends the reason of a write whose outcome is unknown.
const reasonRecordStays = "its record stays in ptah.checkpoints, and a rerun is refused until an operator checks what it changed and deletes the record"

// runOperation runs one document operation. Its preconditions are checked
// first. A write is recorded in the checkpoint store before it is
// dispatched and the record is deleted once the server confirms the
// outcome, so a record that outlives its run marks a unit whose effect is
// unknown: a converging backfill resumes after the key the record saved,
// and any other write is refused until an operator recovers it.
func runOperation(ctx context.Context, conn *connect.Conn, state *runState, changeID string, native *protocol.Envelope, operation docop.Operation) apply.Result {
	if reason := preconditions(ctx, conn, operation); reason != "" {
		return unchanged(reason)
	}
	if operation.Op == docop.Assert {
		return runAssert(ctx, conn, operation)
	}
	if err := conn.PrepareStorage(ctx, model.CheckpointStorage); err != nil {
		if errors.Is(err, connect.ErrForeignStorage) {
			return unchanged("a collection named ptah.checkpoints exists and was not created by the provider; nothing ran")
		}
		return unchanged("the provider's checkpoint store could not be prepared; nothing ran")
	}
	key := changeID + "/" + docop.Digest(native.GetPayload())
	record, found, err := conn.ReadStored(ctx, model.CheckpointStorage, key)
	if err != nil {
		return unchanged("the provider's checkpoint store could not be read; nothing ran")
	}
	if found {
		if operation.Op != docop.Backfill || !operation.Converges {
			return unchanged(reasonEarlierRun)
		}
		if resumable, set := record.Lookup("resumable").BooleanOK(); set && !resumable {
			return unchanged(reasonNotResumable)
		}
		var resume *bson.RawValue
		if value, err := record.LookupErr("resumeAfter"); err == nil {
			resume = &value
		}
		return runBackfill(ctx, conn, state, operation, key, resume, true)
	}
	written := conn.InsertStored(ctx, model.CheckpointStorage, checkpointRecord(key, changeID, native.GetPayload(), operation))
	switch {
	case written.Effect == connect.Done:
	case errors.Is(written.Err, connect.ErrDuplicateKey):
		return unchanged(reasonEarlierRun)
	default:
		return unchanged("the checkpoint store did not confirm the unit's record; nothing ran")
	}
	if operation.Op == docop.Backfill {
		return runBackfill(ctx, conn, state, operation, key, nil, false)
	}
	return runWrite(ctx, conn, operation, key)
}

// checkpointRecord is the record of a write in flight.
func checkpointRecord(key, changeID string, payload []byte, operation docop.Operation) bson.D {
	return bson.D{
		{Key: "_id", Value: key},
		{Key: "changeId", Value: changeID},
		{Key: "digest", Value: docop.Digest(payload)},
		{Key: "op", Value: string(operation.Op)},
		{Key: "collection", Value: operation.Collection},
		{Key: "startedAt", Value: bson.NewDateTimeFromTime(time.Now())},
		{Key: "batches", Value: int64(0)},
		{Key: "modified", Value: int64(0)},
	}
}

// preconditions returns why the operation may not run now, or "". It reads
// the collection and the server; it writes nothing.
func preconditions(ctx context.Context, conn *connect.Conn, operation docop.Operation) string {
	info, err := conn.Collection(ctx, operation.Collection)
	switch {
	case err != nil:
		return "the collection could not be read: " + readReason(err)
	case !info.Exists:
		return "the collection does not exist; a document operation never creates a collection, the schema does"
	case info.Type == "view":
		return "the collection is a view; documents are written to and counted in collections"
	case operation.Op == docop.Backfill && info.Type == "timeseries":
		return "a backfill walks the _id index, which a time-series collection does not have"
	case operation.CollectionUUID != nil && !bytes.Equal(operation.CollectionUUID, info.UUID):
		return "the collection's UUID is not the one the unit names; it was dropped and created again since the unit was written"
	}
	if minimum := operation.MinServerVersion; minimum != "" {
		if ok, err := docop.AtLeast(conn.Info.Version, minimum); err != nil || !ok {
			return "the server is older than the unit's minServerVersion"
		}
	}
	if minimum := operation.MinFeatureCompatibilityVersion; minimum != "" {
		version, err := conn.FeatureCompatibilityVersion(ctx)
		if err != nil {
			return "the server did not report its feature compatibility version, which the unit's minFeatureCompatibilityVersion needs: " + readReason(err)
		}
		if ok, err := docop.AtLeast(version, minimum); err != nil || !ok {
			return "the server's feature compatibility version is older than the unit's minFeatureCompatibilityVersion"
		}
	}
	return ""
}

// readReason names why a read failed, in fixed text.
func readReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "the call ended"
	case errors.Is(err, connect.ErrReadUnauthorized):
		return connect.ErrReadUnauthorized.Error()
	case errors.Is(err, connect.ErrReadRefused):
		return connect.ErrReadRefused.Error()
	case errors.Is(err, connect.ErrTimeLimit):
		return connect.ErrTimeLimit.Error()
	default:
		return connect.ErrUnavailable.Error()
	}
}

// writeReason names why a write did not apply, in fixed text: that it
// stopped part of the way, when it did, and the cause.
func writeReason(err error) string {
	cause := connect.ErrWriteRefused.Error()
	for _, known := range []error{
		connect.ErrDocumentValidation, connect.ErrDuplicateKey, connect.ErrWriteUnauthorized, connect.ErrWriteConcern, connect.ErrTimeLimit, connect.ErrUnavailable,
		context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, known) {
			cause = known.Error()
			break
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		cause = "the call ended after the write was sent"
	}
	if errors.Is(err, connect.ErrPartial) {
		return connect.ErrPartial.Error() + ": " + cause
	}
	return cause
}

// runAssert counts the documents the filter matches, no further than the
// expectation needs, and compares. It writes nothing, so a failed or
// unanswered read changed nothing.
func runAssert(ctx context.Context, conn *connect.Conn, operation docop.Operation) apply.Result {
	limit := int64(1)
	if operation.Count != nil {
		limit = *operation.Count + 1
	}
	n, err := conn.Count(ctx, operation.Collection, operation.Filter, limit)
	if err != nil {
		return unchanged("the assertion's count could not be read: " + readReason(err))
	}
	switch {
	case operation.Count != nil && n < *operation.Count:
		return unchanged("the assertion does not hold: the filter matches fewer documents than the unit's count")
	case operation.Count != nil && n > *operation.Count:
		return unchanged("the assertion does not hold: the filter matches more documents than the unit's count")
	case operation.Expect == docop.ExpectExists && n == 0:
		return unchanged("the assertion does not hold: the filter matches no document, and the unit expects one to exist")
	case operation.Expect == docop.ExpectAbsent && n > 0:
		return unchanged("the assertion does not hold: the filter matches a document, and the unit expects none")
	default:
		return applied("the assertion holds")
	}
}

// writeOptions returns the choices operation states for its write.
func writeOptions(operation docop.Operation) connect.WriteOptions {
	return connect.WriteOptions{Multi: operation.Multi, BypassValidation: operation.BypassDocumentValidation, MaxTime: operation.MaxTime}
}

// reasonConcurrentWriters is why a write of many documents can match more
// than its bound after the count before it said otherwise.
const reasonConcurrentWriters = "documents came to match the filter between the count and the write; the count does not stop concurrent writers"

// bounded counts the documents a write of many documents would match, no
// further than one past its expectedAtMost, and returns why the write may
// not run, or "". The server reports an update or a delete of many
// documents that fails part of the way as changing none, so the read also
// finds a filter the server refuses while that proves nothing changed.
func bounded(ctx context.Context, conn *connect.Conn, operation docop.Operation) string {
	most := *operation.ExpectedAtMost
	n, err := conn.CountWithin(ctx, operation.Collection, operation.Filter, most+1, operation.MaxTime)
	switch {
	case errors.Is(err, connect.ErrTimeLimit):
		return "the count before the write reached the unit's maxTime; nothing was written"
	case err != nil:
		return "the server refused the filter: " + readReason(err)
	case n > most:
		return fmt.Sprintf("the filter matches more documents than the unit's expectedAtMost (%d); nothing was written", most)
	default:
		return ""
	}
}

// runWrite dispatches an insert, an update or a delete whose record is
// written, and settles the record by the outcome.
func runWrite(ctx context.Context, conn *connect.Conn, operation docop.Operation, key string) apply.Result {
	if operation.Multi {
		if reason := bounded(ctx, conn, operation); reason != "" {
			forget(ctx, conn, key)
			return unchanged(reason)
		}
	}
	var written connect.Written
	var message string
	var reached int64
	switch operation.Op {
	case docop.Insert:
		written = conn.Insert(ctx, operation.Collection, operation.Documents, writeOptions(operation))
		message = fmt.Sprintf("inserted %d documents", written.Inserted)
	case docop.Update:
		written = conn.Update(ctx, operation.Collection, operation.Filter, operation.Update, writeOptions(operation))
		message = fmt.Sprintf("matched %d documents and modified %d", written.Matched, written.Modified)
		reached = written.Matched
	default:
		written = conn.Delete(ctx, operation.Collection, operation.Filter, writeOptions(operation))
		message = fmt.Sprintf("deleted %d documents", written.Deleted)
		reached = written.Deleted
	}
	if operation.ExpectedAtMost != nil && reached > *operation.ExpectedAtMost {
		message += fmt.Sprintf(", more than the unit's expectedAtMost (%d): %s", *operation.ExpectedAtMost, reasonConcurrentWriters)
	}
	switch written.Effect {
	case connect.Done:
		forget(ctx, conn, key)
		return applied(message)
	case connect.Unchanged:
		forget(ctx, conn, key)
		return unchanged("the server refused the write, and nothing changed: " + writeReason(written.Err))
	default:
		return uncertain("the write has no confirmed outcome: " + writeReason(written.Err) + "; " + reasonRecordStays)
	}
}

// forget deletes a unit's record once its outcome is confirmed. A record
// the deletion leaves behind makes a rerun of the same unit refuse, which
// is the safe side.
func forget(ctx context.Context, conn *connect.Conn, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
	defer cancel()
	_ = conn.DeleteStored(ctx, model.CheckpointStorage, bson.D{{Key: "_id", Value: key}})
}
