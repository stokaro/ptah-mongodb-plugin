//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"ptah.run/provider-sdk/conformance"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/conformancefixture"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-mongodb-plugin/internal/values"
)

// requires is what a host requires of every provider by default:
// inspection, rendering and execution.
var requires = []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature}

// conformanceConfig is the offline configuration of the suite: the calls
// conformance/fixtures.json records for the release, and an unreachable
// address whose password is the suite's canary.
func conformanceConfig(c *qt.C) conformance.Config {
	c.Helper()
	binary, digest := providerBinary(c)
	calls, err := conformancefixture.Calls()
	c.Assert(err, qt.IsNil)
	return conformance.Config{
		Target:            conformance.Executable(binary, digest),
		ProviderID:        backend.ProviderID,
		RequiredFeatures:  requires,
		CredentialAddress: "mongodb://conformance:" + conformance.Canary + "@127.0.0.1:1/conformance?serverSelectionTimeoutMS=500",
		Calls:             calls,
	}
}

// The provider passes the SDK's conformance suite with no database: the
// handshake, the description and its negotiation, every RPC the description
// offers or does not, offline calls under every host profile, and what its
// refusals say.
func TestConformanceOfflineSubprocess(t *testing.T) {
	c := testcheck.New(t)

	report, err := conformance.Check(c.Context(), conformanceConfig(c))

	c.Assert(err, qt.IsNil)
	c.Assert(report.Err(), qt.IsNil)
	c.Assert(report.Provider.ID, qt.Equals, backend.ProviderID)
}

// An address the provider cannot reach is refused with a reason that names
// the failure and quotes no part of the address.
func TestOpenRefusedOfflineSubprocess(t *testing.T) {
	for _, test := range []struct {
		name, address, want string
	}{
		{"no server", "mongodb://user:s3cret-pass@127.0.0.1:1/app?serverSelectionTimeoutMS=500", "provider open session failed (Unavailable): the MongoDB server did not answer in time"},
		{"an SRV name that does not resolve", "mongodb+srv://user:s3cret-pass@cluster.example.invalid/app",
			"provider open session failed (Unavailable): the SRV record of the address could not be resolved"},
		{"no database", "mongodb://user:s3cret-pass@127.0.0.1:1/?authSource=app",
			"provider open session failed (InvalidArgument): the address names no database: write the target database as the URI path, " +
				"as in mongodb://host:27017/app; authSource names the database that holds the credentials, not the target"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			client := startProvider(c)
			ctx, cancel := context.WithTimeout(c.Context(), time.Minute)
			defer cancel()

			session, err := client.Open(ctx, &protocol.OpenRequest{Engine: model.Engine, Address: test.address})

			c.Assert(err, qt.IsNotNil)
			c.Assert(err.Error(), qt.Equals, test.want)
			c.Assert(session, qt.IsNil)
		})
	}
}

// The provider refuses the handshake of a host that requires sql.analyze,
// which a MongoDB provider does not offer, before any session.
func TestHostRequiringSQLRefusesOfflineSubprocess(t *testing.T) {
	c := testcheck.New(t)
	binary, digest := providerBinary(c)

	client, err := providerruntime.Start(c.Context(), providerruntime.Options{
		Executable: binary, SHA256: digest, ProviderID: backend.ProviderID,
		RequiredFeatures: []string{provider.InspectFeature, provider.RenderFeature, provider.ExecuteFeature, provider.AnalyzeSQLFeature},
	})

	c.Assert(err, qt.ErrorMatches, `provider negotiate failed \(FailedPrecondition\)`)
	c.Assert(client, qt.IsNil)
}

// operationChange is a change whose native operation is o, as the planner
// writes one.
func operationChange(c *qt.C, id string, o model.Operation) *protocol.Change {
	c.Helper()
	subject := model.Subject{Kind: o.Op.Kind(), Name: o.Collection}
	if o.Index != "" {
		subject = model.Subject{Kind: model.KindIndex, Collection: o.Collection, Name: o.Index}
	}
	payload, err := o.Payload()
	c.Assert(err, qt.IsNil)
	value, err := values.Normalize(&protocol.ValueInput{Id: id, Representation: protocol.ValueInput_OPERATION,
		Value: values.Envelope(backend.ProviderID, protocol.ValueInput_OPERATION, subject.Kind, subject, payload)})
	c.Assert(err, qt.IsNil)
	return &protocol.Change{Id: id, Object: subject.Reference(), Operation: &protocol.Change_Native{Native: &protocol.NativeOperation{Value: value, Role: protocol.NativeOperation_STATEMENT}}}
}
