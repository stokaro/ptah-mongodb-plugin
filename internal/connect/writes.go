package connect

import (
	"context"
	"errors"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Effect is what a write is known to have done.
type Effect int

// Effects.
const (
	// Unchanged is a write the server confirmed changed nothing.
	Unchanged Effect = iota + 1
	// Done is a write the server confirmed in whole.
	Done
	// Uncertain is a write that may have changed some documents, or all of
	// them: the reply was lost, the wait ended, the write concern failed, or
	// the server stopped a write of several documents part of the way.
	Uncertain
)

// Written is the result of a write: its effect, the counts the server
// reported, and for a write that is not Done an error with fixed text.
type Written struct {
	Effect   Effect
	Inserted int64
	Matched  int64
	Modified int64
	Deleted  int64
	Err      error
}

// Errors of a write. Each carries fixed text: the server's message can
// quote a document's values.
var (
	// ErrDocumentValidation reports a document the collection's validator
	// refused.
	ErrDocumentValidation = errors.New("a document failed the collection's validation")
	// ErrDuplicateKey reports a document that repeats a unique key.
	ErrDuplicateKey = errors.New("a document repeats a unique key")
	// ErrWriteUnauthorized reports a write the server refused for lack of
	// privilege.
	ErrWriteUnauthorized = errors.New("the server refused the write for lack of privilege")
	// ErrWriteRefused reports a write the server refused for another
	// reason.
	ErrWriteRefused = errors.New("the MongoDB server refused the write")
	// ErrWriteConcern reports a write whose write concern failed: it may
	// have applied and may yet be rolled back.
	ErrWriteConcern = errors.New("the write's write concern failed")
	// ErrPartial reports a write of several documents the server stopped
	// part of the way. MongoDB 8.0 and 9.0 report n and nModified 0 for an
	// update of many documents that fails, whatever it changed before the
	// failure, so the counts do not say how far it got.
	ErrPartial = errors.New("the server stopped a write of several documents part of the way")
)

// Server error codes a write tells apart.
const (
	codeFailedToParse           = 9
	codeNamespaceExists         = 48
	codeDocumentValidation      = 121
	codeNotWritablePrimary      = 10107
	codeNotPrimaryNoSecondaryOk = 13435
)

// refusedAtDispatch are the command error codes with which a server refuses
// a write before it runs it: privilege, a primary that is not one, and an
// update document that does not parse.
var refusedAtDispatch = []int{codeUnauthorized, codeNotWritablePrimary, codeNotPrimaryNoSecondaryOk, codeFailedToParse}

// reach is how many documents a write can change.
type reach int

const (
	// oneDocument is a write of one document at most, so a write error
	// proves it changed nothing.
	oneDocument reach = iota + 1
	// manyDocuments is a write that can stop part of the way.
	manyDocuments
)

// WriteOptions are the choices an author states for a write.
type WriteOptions struct {
	// Multi writes every document the filter matches rather than the first.
	// An insert ignores it.
	Multi bool
	// BypassValidation skips the collection's validator.
	BypassValidation bool
}

func (o WriteOptions) reach() reach {
	if o.Multi {
		return manyDocuments
	}
	return oneDocument
}

// written classifies the error of a write that was dispatched.
func written(ctx context.Context, err error, scope reach) Written {
	if err == nil {
		return Written{Effect: Done}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Written{Effect: Uncertain, Err: ctxErr}
	}
	if mongo.IsTimeout(err) || mongo.IsNetworkError(err) {
		return Written{Effect: Uncertain, Err: ErrUnavailable}
	}
	if _, ok := errors.AsType[mongo.MarshalError](err); ok {
		// The driver could not encode the command, so it sent nothing.
		return Written{Effect: Unchanged, Err: ErrWriteRefused}
	}
	var codes []int
	var writeException mongo.WriteException
	var bulkException mongo.BulkWriteException
	switch {
	case errors.As(err, &writeException):
		if writeException.WriteConcernError != nil {
			return Written{Effect: Uncertain, Err: ErrWriteConcern}
		}
		for _, failure := range writeException.WriteErrors {
			codes = append(codes, failure.Code)
		}
	case errors.As(err, &bulkException):
		if bulkException.WriteConcernError != nil {
			return Written{Effect: Uncertain, Err: ErrWriteConcern}
		}
		for _, failure := range bulkException.WriteErrors {
			codes = append(codes, failure.Code)
		}
	default:
		var serverErr mongo.ServerError
		if errors.As(err, &serverErr) && slices.ContainsFunc(refusedAtDispatch, serverErr.HasErrorCode) {
			return Written{Effect: Unchanged, Err: refusal(serverErr.HasErrorCode)}
		}
		if errors.As(err, &serverErr) && scope == oneDocument {
			return Written{Effect: Unchanged, Err: refusal(serverErr.HasErrorCode)}
		}
		return Written{Effect: Uncertain, Err: ErrWriteRefused}
	}
	has := func(code int) bool { return slices.Contains(codes, code) }
	if scope == oneDocument || len(codes) != 0 && !slices.ContainsFunc(codes, func(code int) bool { return code != codeFailedToParse }) {
		return Written{Effect: Unchanged, Err: refusal(has)}
	}
	return Written{Effect: Uncertain, Err: errors.Join(ErrPartial, refusal(has))}
}

// refusal names the reason of a refused write by its code.
func refusal(has func(int) bool) error {
	switch {
	case has(codeDocumentValidation):
		return ErrDocumentValidation
	case has(11000), has(11001), has(12582):
		return ErrDuplicateKey
	case has(codeUnauthorized):
		return ErrWriteUnauthorized
	default:
		return ErrWriteRefused
	}
}

// Insert inserts documents into collection in order, stopping at the first
// that fails. A failure at the first document changed nothing; a later one
// is Uncertain, since the documents before it were inserted.
func (c *Conn) Insert(ctx context.Context, collection string, documents []bson.Raw, write WriteOptions) Written {
	items := make([]any, 0, len(documents))
	for _, doc := range documents {
		items = append(items, doc)
	}
	opts := options.InsertMany().SetOrdered(true)
	if write.BypassValidation {
		opts.SetBypassDocumentValidation(true)
	}
	_, err := c.database.Collection(collection).InsertMany(ctx, items, opts)
	scope := manyDocuments
	if len(documents) == 1 {
		scope = oneDocument
	}
	result := written(ctx, err, scope)
	var bulkException mongo.BulkWriteException
	if result.Effect == Uncertain && errors.As(err, &bulkException) && bulkException.WriteConcernError == nil &&
		len(bulkException.WriteErrors) == 1 && bulkException.WriteErrors[0].Index == 0 {
		result = Written{Effect: Unchanged, Err: refusal(func(code int) bool { return bulkException.WriteErrors[0].Code == code })}
	}
	if result.Effect == Done {
		result.Inserted = int64(len(documents))
	}
	return result
}

// updateArgument returns update in a form the driver sends: a document,
// or a pipeline as a list of stage documents. The driver does not encode a
// bson.RawValue as an update.
func updateArgument(update bson.RawValue) (any, error) {
	if doc, ok := update.DocumentOK(); ok {
		return doc, nil
	}
	stages, err := update.Array().Values()
	if err != nil {
		return nil, err
	}
	pipeline := make(bson.A, 0, len(stages))
	for _, stage := range stages {
		doc, ok := stage.DocumentOK()
		if !ok {
			return nil, errors.New("a pipeline stage is not a document")
		}
		pipeline = append(pipeline, doc)
	}
	return pipeline, nil
}

// Update applies update, a document of update operators or a pipeline, to
// the first document filter matches, or to every one with Multi.
func (c *Conn) Update(ctx context.Context, collection string, filter bson.Raw, update bson.RawValue, write WriteOptions) Written {
	argument, err := updateArgument(update)
	if err != nil {
		return Written{Effect: Unchanged, Err: ErrWriteRefused}
	}
	coll := c.database.Collection(collection)
	var result *mongo.UpdateResult
	if write.Multi {
		opts := options.UpdateMany()
		if write.BypassValidation {
			opts.SetBypassDocumentValidation(true)
		}
		result, err = coll.UpdateMany(ctx, filter, argument, opts)
	} else {
		opts := options.UpdateOne()
		if write.BypassValidation {
			opts.SetBypassDocumentValidation(true)
		}
		result, err = coll.UpdateOne(ctx, filter, argument, opts)
	}
	out := written(ctx, err, write.reach())
	if out.Effect == Done && result != nil {
		out.Matched, out.Modified = result.MatchedCount, result.ModifiedCount
	}
	return out
}

// UpdateIDs applies update to the documents of ids that filter still
// matches: one batch of a backfill.
func (c *Conn) UpdateIDs(ctx context.Context, collection string, ids []bson.RawValue, filter bson.Raw, update bson.RawValue, write WriteOptions) Written {
	in := make(bson.A, 0, len(ids))
	for _, id := range ids {
		in = append(in, id)
	}
	selected, err := bson.Marshal(bson.D{{Key: "$and", Value: bson.A{bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: in}}}}, filter}}})
	if err != nil {
		return Written{Effect: Unchanged, Err: ErrWriteRefused}
	}
	return c.Update(ctx, collection, selected, update, WriteOptions{Multi: true, BypassValidation: write.BypassValidation})
}

// Delete deletes the first document filter matches, or every one with
// Multi.
func (c *Conn) Delete(ctx context.Context, collection string, filter bson.Raw, write WriteOptions) Written {
	coll := c.database.Collection(collection)
	var result *mongo.DeleteResult
	var err error
	if write.Multi {
		result, err = coll.DeleteMany(ctx, filter)
	} else {
		result, err = coll.DeleteOne(ctx, filter)
	}
	out := written(ctx, err, write.reach())
	if out.Effect == Done && result != nil {
		out.Deleted = result.DeletedCount
	}
	return out
}

// Count returns how many documents of collection filter matches, counting
// no further than limit when limit is positive.
func (c *Conn) Count(ctx context.Context, collection string, filter bson.Raw, limit int64) (int64, error) {
	opts := options.Count()
	if limit > 0 {
		opts.SetLimit(limit)
	}
	n, err := c.database.Collection(collection).CountDocuments(ctx, filter, opts)
	if err != nil {
		return 0, readError(ctx, err)
	}
	return n, nil
}

// SelectIDs returns the _id of up to limit documents filter matches, in _id
// order, after the _id after when it is set. It walks the _id index from
// after, so it continues across BSON type brackets, which a $gt on _id does
// not.
func (c *Conn) SelectIDs(ctx context.Context, collection string, filter bson.Raw, after *bson.RawValue, limit int32) ([]bson.RawValue, error) {
	opts := options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}).SetSort(bson.D{{Key: "_id", Value: 1}}).
		SetHint(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit) + 1).SetBatchSize(limit + 1)
	if after != nil {
		opts.SetMin(bson.D{{Key: "_id", Value: *after}})
	}
	cursor, err := c.database.Collection(collection).Find(ctx, filter, opts)
	if err != nil {
		return nil, readError(ctx, err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	var ids []bson.RawValue
	for cursor.Next(ctx) {
		id := cursor.Current.Lookup("_id")
		if after != nil && id.Type == after.Type && slices.Equal(id.Value, after.Value) {
			continue
		}
		if len(ids) < int(limit) {
			ids = append(ids, bson.RawValue{Type: id.Type, Value: slices.Clone(id.Value)})
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, readError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

// readError classifies the error of a read: the context's error, or one
// with fixed text.
func readError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var serverErr mongo.ServerError
	switch {
	case errors.As(err, &serverErr) && serverErr.HasErrorCode(codeUnauthorized):
		return ErrReadUnauthorized
	case errors.As(err, &serverErr):
		return ErrReadRefused
	default:
		return ErrUnavailable
	}
}

// Errors of a read.
var (
	// ErrReadUnauthorized reports a read the server refused for lack of
	// privilege.
	ErrReadUnauthorized = errors.New("the server refused the read for lack of privilege")
	// ErrReadRefused reports a read the server refused, such as a filter it
	// does not accept.
	ErrReadRefused = errors.New("the MongoDB server refused the read")
)

// CollectionInfo is what listCollections says about one name.
type CollectionInfo struct {
	Exists bool
	// Type is collection, timeseries or view.
	Type string
	// UUID is the collection's UUID; empty for a view.
	UUID []byte
	// Options are the collection's options.
	Options bson.Raw
}

// Collection reads what listCollections reports for name.
func (c *Conn) Collection(ctx context.Context, name string) (CollectionInfo, error) {
	cursor, err := c.database.ListCollections(ctx, bson.D{{Key: "name", Value: name}}, options.ListCollections().SetNameOnly(false))
	if err != nil {
		return CollectionInfo{}, readError(ctx, err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	var info CollectionInfo
	for cursor.Next(ctx) {
		entry := cursor.Current
		info.Exists = true
		info.Type, _ = entry.Lookup("type").StringValueOK()
		if subtype, data, ok := entry.Lookup("info", "uuid").BinaryOK(); ok && subtype == bson.TypeBinaryUUID {
			info.UUID = slices.Clone(data)
		}
		if opts, ok := entry.Lookup("options").DocumentOK(); ok {
			info.Options = slices.Clone(opts)
		}
	}
	if err := cursor.Err(); err != nil {
		return CollectionInfo{}, readError(ctx, err)
	}
	return info, ctx.Err()
}

// FeatureCompatibilityVersion reads the server's featureCompatibilityVersion,
// which getParameter reports to a user with that privilege on the cluster.
func (c *Conn) FeatureCompatibilityVersion(ctx context.Context) (string, error) {
	reply, err := c.client.Database("admin").RunCommand(ctx, bson.D{{Key: "getParameter", Value: 1}, {Key: "featureCompatibilityVersion", Value: 1}}).Raw()
	if err != nil {
		return "", readError(ctx, err)
	}
	version, ok := reply.Lookup("featureCompatibilityVersion", "version").StringValueOK()
	if !ok {
		return "", ErrReadRefused
	}
	return version, nil
}
