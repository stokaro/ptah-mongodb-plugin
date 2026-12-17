package backend

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/apply"
	"github.com/stokaro/ptah-mongodb-plugin/internal/connect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// backfill is one run of a backfill unit.
type backfill struct {
	conn      *connect.Conn
	state     *runState
	operation docop.Operation
	key       string
	// resumed says the run continues a record an earlier run left.
	resumed bool
	// after is the last _id of the last batch whose progress is saved.
	after    *bson.RawValue
	batches  int64
	modified int64
}

// runBackfill updates the documents the filter matches in batches, in _id
// order: it selects up to batchSize _ids after the last saved one, updates
// those the filter still matches, and saves the last _id in the unit's
// record before the next batch. A batch that selects nothing ends the
// loop. A converging backfill then checks that the filter matches no
// document. Between batches the run stops at its time budget, at the end
// of the call and when the session lost its lock; its progress stays saved.
func runBackfill(ctx context.Context, conn *connect.Conn, state *runState, operation docop.Operation, key string, after *bson.RawValue, resumed bool) apply.Result {
	b := &backfill{conn: conn, state: state, operation: operation, key: key, resumed: resumed, after: after}
	start := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return b.stop(ctx, "the call ended between batches")
		}
		if operation.TimeBudget > 0 && b.batches > 0 && time.Since(start) >= operation.TimeBudget {
			return b.stop(ctx, "the backfill reached its time budget")
		}
		if err := checkLocks(ctx, conn, state); err != nil {
			return b.stop(ctx, err.Error())
		}
		ids, err := conn.SelectIDs(ctx, operation.Collection, operation.Filter, b.after, operation.BatchSize)
		if err != nil {
			return b.stop(ctx, "a batch could not be selected: "+readReason(err))
		}
		if len(ids) == 0 {
			break
		}
		written := conn.UpdateIDs(ctx, operation.Collection, ids, operation.Filter, operation.Update, writeOptions(operation))
		if written.Effect == connect.Unchanged {
			return b.stop(ctx, "the server refused a batch, and the batch changed nothing: "+writeReason(written.Err))
		}
		if written.Effect != connect.Done {
			return uncertain(fmt.Sprintf("a batch has no confirmed outcome after %d saved batches: %s; %s", b.batches, writeReason(written.Err), b.next()))
		}
		b.batches++
		b.modified += written.Modified
		if operation.Converges {
			if result, diverged := b.checkConverging(ctx, ids); diverged {
				return result
			}
		}
		b.after = &ids[len(ids)-1]
		if !b.save(ctx, bson.D{{Key: "$set", Value: bson.D{
			{Key: "resumeAfter", Value: *b.after}, {Key: "batches", Value: b.batches}, {Key: "modified", Value: b.modified},
			{Key: "updatedAt", Value: bson.NewDateTimeFromTime(time.Now())},
		}}}) {
			return uncertain(fmt.Sprintf("the progress of batch %d could not be saved; %s", b.batches, b.next()))
		}
	}
	return b.finish(ctx)
}

// reasonDiverged is why a backfill that declares converges stopped after a
// batch whose documents its filter still matches.
const reasonDiverged = "documents of the batch still match its filter after the update, so the update does not take a document out of the filter " +
	"and a resumed or repeated run would apply it again"

// checkConverging checks, after a batch of a converging backfill, that the
// filter matches none of the batch's documents. A match means the author's
// converges is false, and a resumed run would update those documents
// again: the run stops, and the record is marked so that no run resumes
// it.
func (b *backfill) checkConverging(ctx context.Context, ids []bson.RawValue) (apply.Result, bool) {
	matched, err := b.conn.MatchAmongIDs(ctx, b.operation.Collection, ids, b.operation.Filter)
	if err != nil {
		return uncertain(fmt.Sprintf("the check after batch %d could not count the documents the filter still matches: %s; %s",
			b.batches, readReason(err), b.next())), true
	}
	if !matched {
		return apply.Result{}, false
	}
	refused := fmt.Sprintf("the backfill of collection %q declares converges, and it stopped after batch %d: %s; ", b.operation.Collection, b.batches, reasonDiverged)
	if !b.save(ctx, bson.D{
		{Key: "$set", Value: bson.D{{Key: "resumable", Value: false}, {Key: "batches", Value: b.batches}, {Key: "modified", Value: b.modified}}},
		{Key: "$unset", Value: bson.D{{Key: "resumeAfter", Value: ""}}},
	}) {
		return uncertain(refused + "its record could not be marked as not resumable, so a rerun would resume it: correct the unit before it runs again"), true
	}
	return uncertain(refused + "its record stays in ptah.checkpoints, marked as not resumable, and a rerun is refused until an operator " +
		"checks what it changed and deletes the record"), true
}

// finish ends a loop that found no more documents: a converging backfill
// checks that its filter matches nothing, then the record goes.
func (b *backfill) finish(ctx context.Context) apply.Result {
	if b.operation.Converges {
		n, err := b.conn.Count(ctx, b.operation.Collection, b.operation.Filter, 1)
		if err != nil {
			return uncertain("the backfill's final check could not count the documents its filter matches: " + readReason(err) + "; " + b.next())
		}
		if n > 0 {
			// A document the loop passed, such as one inserted behind it,
			// still matches. The next run sweeps from the first _id.
			b.save(ctx, bson.D{{Key: "$unset", Value: bson.D{{Key: "resumeAfter", Value: ""}}}})
			return uncertain("the backfill went through every batch and its filter still matches a document, so it did not converge; " +
				"its record stays in ptah.checkpoints, and a rerun sweeps again from the first _id")
		}
	}
	forget(ctx, b.conn, b.key)
	return applied(fmt.Sprintf("modified %d documents in %d batches", b.modified, b.batches))
}

// stop ends the run before the loop found no more documents. A fresh run
// that changed nothing deletes its record and changed nothing; any other
// stop leaves the unit's effect partial, its progress saved.
func (b *backfill) stop(ctx context.Context, why string) apply.Result {
	if b.batches == 0 && !b.resumed {
		forget(ctx, b.conn, b.key)
		return unchanged(why + "; no batch ran")
	}
	return uncertain(fmt.Sprintf("%s after %d batches; %s", why, b.batches, b.next()))
}

// next says what a rerun of the unit does.
func (b *backfill) next() string {
	if b.operation.Converges {
		return "the progress is saved in ptah.checkpoints, and a rerun resumes after it"
	}
	return "the backfill does not declare converges, so a rerun is refused until an operator checks what it changed and deletes its record from ptah.checkpoints"
}

// save writes the unit's record, even after the call ended.
func (b *backfill) save(ctx context.Context, update bson.D) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepingTimeout)
	defer cancel()
	written := b.conn.UpdateStored(ctx, model.CheckpointStorage, bson.D{{Key: "_id", Value: b.key}}, update)
	return written.Effect == connect.Done && written.Matched == 1
}
