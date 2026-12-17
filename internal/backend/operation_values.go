package backend

import (
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
)

// normalizeValue normalizes a document operation under its own model and
// every other value under the models of the provider's objects.
func normalizeValue(input *protocol.ValueInput) (*protocol.NormalizedValue, error) {
	if input.GetValue().GetKind() == docop.Kind {
		return docop.Normalize(ProviderID, input)
	}
	return normalize(input)
}
