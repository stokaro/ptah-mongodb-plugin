//go:build integration

package integration_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// A host serves the provider only when it speaks the contract the provider's
// description requires. The host runs provider.CheckContract on the
// description it receives, and Ptah reports a ContractError as
// provider_incompatible with its text. These tests read the description from
// the built executable, so they hold the minimum the release declares.

// A host of contract 26.9, or of a later 26.x, serves the provider.
func TestContractOfflineSubprocess_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	minimum := provider.MinimumContract(startProvider(c).Description())

	for _, host := range []*protocol.ContractVersion{{Major: 26, Minor: 9}, {Major: 26, Minor: 12}} {
		c.Assert(provider.CheckContract(host, minimum), qt.IsNil, qt.Commentf("host %s", provider.ContractString(host)))
	}
}

// A host of an earlier 26.x, or of another major, refuses the provider with a
// diagnostic that names both contracts.
func TestContractOfflineSubprocess_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	minimum := provider.MinimumContract(startProvider(c).Description())

	for _, test := range []struct {
		host *protocol.ContractVersion
		want string
	}{
		{&protocol.ContractVersion{Major: 26, Minor: 8}, "provider requires contract 26.9 or a later minor of it; this host speaks 26.8"},
		{&protocol.ContractVersion{Major: 26}, "provider requires contract 26.9 or a later minor of it; this host speaks 26.0"},
		{&protocol.ContractVersion{Major: 27, Minor: 9}, "provider requires contract 26.9 or a later minor of it; this host speaks 27.9"},
	} {
		t.Run(provider.ContractString(test.host), func(t *testing.T) {
			c := testcheck.New(t)

			err := provider.CheckContract(test.host, minimum)

			c.Assert(err, qt.ErrorIs, provider.ErrProtocol)
			c.Assert(err, qt.ErrorMatches, test.want)
		})
	}
}
