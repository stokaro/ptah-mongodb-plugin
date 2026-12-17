package model

// The collections the provider keeps its own state in, in the target
// database. None of them is a collection a schema manages: inspection
// reports each as reserved storage once its layout proves the provider
// created it, and a document operation never names one.
const (
	// HistoryCollection holds one document for each history table the host
	// names, with every revision of that history.
	HistoryCollection = "ptah.history"
	// LockCollection holds one document for each migration lock a session
	// holds.
	LockCollection = "ptah.locks"
	// CheckpointCollection holds one document for each document operation
	// that was dispatched and has no confirmed outcome yet, with the resume
	// key of a backfill.
	CheckpointCollection = "ptah.checkpoints"
)

// StoragePurpose is what a storage collection holds.
type StoragePurpose int

// Storage purposes.
const (
	// NoStorage is the purpose of a collection the provider does not keep
	// its state in.
	NoStorage StoragePurpose = iota
	// HistoryStorage holds migration history.
	HistoryStorage
	// LockStorage holds migration locks.
	LockStorage
	// CheckpointStorage holds the progress of document operations.
	CheckpointStorage
)

// StorageCollection returns the purpose of a collection name the provider
// keeps its state in, or NoStorage.
func StorageCollection(name string) StoragePurpose {
	switch name {
	case HistoryCollection:
		return HistoryStorage
	case LockCollection:
		return LockStorage
	case CheckpointCollection:
		return CheckpointStorage
	default:
		return NoStorage
	}
}

// StorageLayout is the title of the $jsonSchema validator each storage
// collection is created with. A collection of a storage name whose validator
// carries another title, or none, was not created by this provider, and the
// provider neither reads nor writes it.
func StorageLayout(purpose StoragePurpose) string {
	switch purpose {
	case HistoryStorage:
		return "ptah.run/mongodb history layout 1"
	case LockStorage:
		return "ptah.run/mongodb lock layout 1"
	case CheckpointStorage:
		return "ptah.run/mongodb checkpoint layout 1"
	default:
		return ""
	}
}
