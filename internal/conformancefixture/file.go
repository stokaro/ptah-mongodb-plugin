package conformancefixture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"ptah.run/provider-sdk/conformance"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
)

// fixtureFile is the fixture file ptah-provider-conformance reads with
// -fixtures: requests, units and render requests in the protocol's JSON
// mapping.
type fixtureFile struct {
	Calls  []fixtureCall               `json:"calls"`
	Models []conformance.ModelIdentity `json:"models"`
	Live   fixtureLive                 `json:"live"`
}

type fixtureCall struct {
	Name    string          `json:"name"`
	Method  string          `json:"method"`
	Request json.RawMessage `json:"request"`
	Refused bool            `json:"refused,omitempty"`
}

type fixtureLive struct {
	Changes []fixtureChange   `json:"changes"`
	Refused []json.RawMessage `json:"refused"`
}

type fixtureChange struct {
	Name   string      `json:"name"`
	Apply  fixtureStep `json:"apply"`
	Revert fixtureStep `json:"revert"`
}

type fixtureStep struct {
	Render json.RawMessage   `json:"render,omitempty"`
	Units  []json.RawMessage `json:"units,omitempty"`
}

// Fixtures writes the fixture file of Calls, Changes and Refused. The model
// identities are a record: those of recorded, the file as it stands, are
// kept in their order, and the provider's own identities missing from it
// follow, so that a value of an earlier release goes on being read.
// recorded may be empty.
func Fixtures(ctx context.Context, recorded []byte) ([]byte, error) {
	var file fixtureFile
	if len(bytes.TrimSpace(recorded)) != 0 {
		var earlier fixtureFile
		if err := json.Unmarshal(recorded, &earlier); err != nil {
			return nil, fmt.Errorf("read the recorded fixtures: %w", err)
		}
		file.Models = earlier.Models
	}
	for _, identity := range conformance.ModelIdentities(backend.Description()) {
		if !slices.Contains(file.Models, identity) {
			file.Models = append(file.Models, identity)
		}
	}
	calls, err := Calls()
	if err != nil {
		return nil, err
	}
	for _, call := range calls {
		method, err := method(call.Request)
		if err != nil {
			return nil, fmt.Errorf("call %s: %w", call.Name, err)
		}
		request, err := message(call.Request)
		if err != nil {
			return nil, fmt.Errorf("call %s: %w", call.Name, err)
		}
		file.Calls = append(file.Calls, fixtureCall{Name: call.Name, Method: method, Request: request, Refused: call.Refused})
	}
	changes, err := Changes()
	if err != nil {
		return nil, err
	}
	for _, change := range changes {
		apply, err := step(change.Apply)
		if err != nil {
			return nil, fmt.Errorf("change %s: %w", change.Name, err)
		}
		revert, err := step(change.Revert)
		if err != nil {
			return nil, fmt.Errorf("change %s: %w", change.Name, err)
		}
		file.Live.Changes = append(file.Live.Changes, fixtureChange{Name: change.Name, Apply: apply, Revert: revert})
	}
	refused, err := Refused(ctx)
	if err != nil {
		return nil, err
	}
	if file.Live.Refused, err = messages(refused); err != nil {
		return nil, err
	}
	compact, err := json.Marshal(file)
	if err != nil {
		return nil, err
	}
	// protojson varies its spacing from run to run; indenting the whole
	// document fixes it.
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// method names the method of the provider service that takes request.
func method(request proto.Message) (string, error) {
	name := request.ProtoReflect().Descriptor().FullName()
	methods := protocol.File_protocol_experimental_provider_proto.Services().ByName("Provider").Methods()
	for i := range methods.Len() {
		if methods.Get(i).Input().FullName() == name {
			return string(methods.Get(i).Name()), nil
		}
	}
	return "", fmt.Errorf("no method of the provider service takes %s", name)
}

func message(m proto.Message) (json.RawMessage, error) {
	out, err := protojson.Marshal(m)
	return json.RawMessage(out), err
}

func messages(units []*protocol.Unit) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(units))
	for _, unit := range units {
		raw, err := message(unit)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, nil
}

func step(s conformance.Step) (fixtureStep, error) {
	var out fixtureStep
	if s.Render != nil {
		raw, err := message(s.Render)
		if err != nil {
			return out, err
		}
		out.Render = raw
	}
	units, err := messages(s.Units)
	if len(units) != 0 {
		out.Units = units
	}
	return out, err
}
