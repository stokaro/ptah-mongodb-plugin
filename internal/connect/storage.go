package connect

import (
	"context"
	"errors"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"github.com/stokaro/ptah-mongodb-plugin/internal/inspect"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// ErrForeignStorage reports a collection of a storage name that the
// provider did not create: it is a view, or its validator does not carry the
// provider's layout. The provider neither reads nor writes it.
var ErrForeignStorage = errors.New("a collection of the provider's storage name exists and its layout is not the provider's")

// requiredFields are the fields every document of a storage collection
// holds, which its validator requires.
var requiredFields = map[model.StoragePurpose][]string{
	model.HistoryStorage:    {"_id", "version", "revisions"},
	model.LockStorage:       {"_id", "owner", "acquiredAt", "holder"},
	model.CheckpointStorage: {"_id", "changeId", "digest", "op", "collection", "startedAt"},
}

func storageName(purpose model.StoragePurpose) string {
	switch purpose {
	case model.HistoryStorage:
		return model.HistoryCollection
	case model.LockStorage:
		return model.LockCollection
	default:
		return model.CheckpointCollection
	}
}

// storage returns a storage collection. Its writes wait for a majority, so
// a write the server acknowledged survives a failover of a replica set.
func (c *Conn) storage(purpose model.StoragePurpose) *mongo.Collection {
	return c.database.Collection(storageName(purpose), options.Collection().SetWriteConcern(writeconcern.Majority()))
}

// StorageLayout reports whether purpose's storage collection exists. It
// returns ErrForeignStorage for a collection of that name the provider did
// not create.
func (c *Conn) StorageLayout(ctx context.Context, purpose model.StoragePurpose) (bool, error) {
	info, err := c.Collection(ctx, storageName(purpose))
	if err != nil || !info.Exists {
		return false, err
	}
	if !inspect.OwnStorage(purpose, info.Type, info.Options) {
		return false, ErrForeignStorage
	}
	return true, nil
}

// PrepareStorage creates purpose's storage collection when it is missing,
// with a validator that carries the provider's layout, and verifies it when
// it exists. Two sessions that prepare at once both succeed.
func (c *Conn) PrepareStorage(ctx context.Context, purpose model.StoragePurpose) error {
	exists, err := c.StorageLayout(ctx, purpose)
	if err != nil || exists {
		return err
	}
	validator := bson.D{{Key: "$jsonSchema", Value: bson.D{
		{Key: "title", Value: model.StorageLayout(purpose)},
		{Key: "bsonType", Value: "object"},
		{Key: "required", Value: requiredFields[purpose]},
	}}}
	opts := options.CreateCollection().SetValidator(validator).SetValidationLevel("strict").SetValidationAction("error")
	err = c.database.CreateCollection(ctx, storageName(purpose), opts)
	var serverErr mongo.ServerError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &serverErr) && serverErr.HasErrorCode(codeNamespaceExists):
		exists, err = c.StorageLayout(ctx, purpose)
		if err == nil && !exists {
			return ErrForeignStorage
		}
		return err
	default:
		if ctx.Err() != nil || mongo.IsTimeout(err) || mongo.IsNetworkError(err) {
			return errors.Join(ErrStorageUncertain, readError(ctx, err))
		}
		return refusal(serverErrorCode(err))
	}
}

// ErrStorageUncertain reports a creation of a storage collection whose
// outcome is unknown.
var ErrStorageUncertain = errors.New("the creation of the provider's storage has no confirmed outcome")

func serverErrorCode(err error) func(int) bool {
	if serverErr, ok := errors.AsType[mongo.ServerError](err); ok {
		return serverErr.HasErrorCode
	}
	return func(int) bool { return false }
}

// ReadStored reads the document _id of purpose's storage collection. found
// is false when the collection or the document does not exist.
func (c *Conn) ReadStored(ctx context.Context, purpose model.StoragePurpose, id string) (doc bson.Raw, found bool, err error) {
	raw, err := c.storage(purpose).FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, readError(ctx, err)
	}
	return slices.Clone(raw), true, nil
}

// InsertStored inserts doc into purpose's storage collection. A document of
// the same _id makes the write Unchanged with ErrDuplicateKey.
func (c *Conn) InsertStored(ctx context.Context, purpose model.StoragePurpose, doc bson.D) Written {
	_, err := c.storage(purpose).InsertOne(ctx, doc)
	return written(ctx, err, oneDocument)
}

// ReplaceStored replaces the document of purpose's storage collection that
// filter matches with doc: a compare-and-swap when filter names the fields
// the caller read. Matched is 0 when no document matched.
func (c *Conn) ReplaceStored(ctx context.Context, purpose model.StoragePurpose, filter, doc bson.D) Written {
	result, err := c.storage(purpose).ReplaceOne(ctx, filter, doc)
	out := written(ctx, err, oneDocument)
	if out.Effect == Done && result != nil {
		out.Matched, out.Modified = result.MatchedCount, result.ModifiedCount
	}
	return out
}

// UpdateStored applies update to the document of purpose's storage
// collection that filter matches.
func (c *Conn) UpdateStored(ctx context.Context, purpose model.StoragePurpose, filter, update bson.D) Written {
	result, err := c.storage(purpose).UpdateOne(ctx, filter, update)
	out := written(ctx, err, oneDocument)
	if out.Effect == Done && result != nil {
		out.Matched, out.Modified = result.MatchedCount, result.ModifiedCount
	}
	return out
}

// DeleteStored deletes the document of purpose's storage collection that
// filter matches. Deleted is 0 when none did.
func (c *Conn) DeleteStored(ctx context.Context, purpose model.StoragePurpose, filter bson.D) Written {
	result, err := c.storage(purpose).DeleteOne(ctx, filter)
	out := written(ctx, err, oneDocument)
	if out.Effect == Done && result != nil {
		out.Deleted = result.DeletedCount
	}
	return out
}
