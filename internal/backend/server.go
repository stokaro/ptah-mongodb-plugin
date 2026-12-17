package backend

import "ptah.run/provider-sdk/runtime"

// Server joins the description with the services that implement it. Each
// service the description offers has an implementation, and runtime.Serve
// refuses a server where the two differ.
func Server() runtime.Server {
	mongodb := New()
	return runtime.Server{
		Description:     Description(),
		Sessions:        mongodb,
		Inspector:       mongodb,
		ValueNormalizer: mongodb,
		ModelComparer:   mongodb,

		// The declarative schema workflow.
		Renderer:         mongodb,
		Executor:         mongodb,
		SourceDecoder:    mongodb,
		SourceEncoder:    mongodb,
		ValueConverter:   mongodb,
		FeaturePlanner:   mongodb,
		DatabaseContexts: mongodb,

		// Versioned migrations.
		Transactions:     mongodb,
		History:          mongodb,
		Locks:            mongodb,
		MigrationSplits:  mongodb,
		MigrationEncoder: mongodb,
		ChangeReverser:   mongodb,
	}
}
