package connect

// White-box testing required: dispatchError classifies the driver's error
// types, and a black-box test would need a server that fails each way on
// demand; the live suite holds the refusals and the unknown outcome a server
// can produce, this test holds the classification of every type.

import (
	"context"
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

var reply = bson.Raw{5, 0, 0, 0, 0}

// A command the server answered with an error that proves no effect is
// refused; a command never sent is not sent; everything else is an unknown
// outcome.
func TestDispatchError(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name string
		ctx  context.Context
		err  error
		want error
	}{
		{"no server selected", context.Background(), topology.ServerSelectionError{Wrapped: errors.New("no server")}, ErrNotSent},
		{"a disconnected client", context.Background(), mongo.ErrClientDisconnected, ErrNotSent},
		{"a refusal", context.Background(), mongo.CommandError{Code: 48, Name: "NamespaceExists", Raw: reply}, &RefusedError{Code: 48, Name: "NamespaceExists"}},
		{"a refusal after the call was canceled", canceled, mongo.CommandError{Code: 48, Name: "NamespaceExists", Raw: reply}, ErrOutcome},
		{"a network error", context.Background(), mongo.CommandError{Code: 48, Raw: reply, Labels: []string{driver.NetworkError}}, ErrOutcome},
		{"an interrupted command", context.Background(), mongo.CommandError{Code: 11601, Name: "Interrupted", Raw: reply}, ErrOutcome},
		{"a step-down", context.Background(), mongo.CommandError{Code: 189, Name: "PrimarySteppedDown", Raw: reply}, ErrOutcome},
		{"a server time limit", context.Background(), mongo.CommandError{Code: 50, Name: "MaxTimeMSExpired", Raw: reply}, ErrOutcome},
		{"an error with no server reply", context.Background(), mongo.CommandError{Code: 48, Name: "NamespaceExists"}, ErrOutcome},
		{"an error with no code", context.Background(), mongo.CommandError{Raw: reply}, ErrOutcome},
		{"a write concern error", context.Background(), driver.WriteCommandError{WriteConcernError: &driver.WriteConcernError{Code: 64}}, ErrOutcome},
		{"a deadline", context.Background(), context.DeadlineExceeded, ErrOutcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)

			got := dispatchError(test.ctx, test.err)

			c.Assert(got.Error(), qt.Equals, test.want.Error())
		})
	}
}
