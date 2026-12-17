package plan

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

func (r *run) collectionOperations(c *change) ([]model.Operation, *refusal, error) {
	name := c.subject.Name
	switch c.value.Action {
	case model.ActionCreate:
		after, err := model.DecodeCollection(c.value.After, model.Desired)
		if err != nil {
			return nil, nil, err
		}
		return []model.Operation{gated(model.Operation{Op: model.OpCreateCollection, Collection: name, Body: after.Options})}, nil, nil
	case model.ActionDrop:
		before, err := model.DecodeCollection(c.value.Before, model.Observed)
		if err != nil {
			return nil, nil, err
		}
		if refused := r.readByViews(c.subject); refused != nil {
			return nil, refused, nil
		}
		return []model.Operation{{Op: model.OpDropCollection, Collection: name, Expect: model.Expectation{UUID: observedUUID(before), Options: before.Options}}}, nil, nil
	case model.ActionRename:
		return r.rename(c)
	default:
		before, err := model.DecodeCollection(c.value.Before, model.Observed)
		if err != nil {
			return nil, nil, err
		}
		after, err := model.DecodeCollection(c.value.After, model.Desired)
		if err != nil {
			return nil, nil, err
		}
		return modifications(name, before, after)
	}
}

// rename plans renameCollection and then the collMod steps of what else
// differs, on the new name. The rename expects the collection's UUID and
// its options under the old name; the server refuses a new name it holds
// (NamespaceExists, 48), since the command never drops a target. The steps
// after it expect the same UUID: a rename within a database keeps it.
func (r *run) rename(c *change) ([]model.Operation, *refusal, error) {
	from, to := c.value.From, c.value.To
	before, err := model.DecodeCollection(c.value.Before, model.Observed)
	if err != nil {
		return nil, nil, err
	}
	after, err := model.DecodeCollection(c.value.After, model.Desired)
	if err != nil {
		return nil, nil, err
	}
	if before.Shape() == model.ShapeTimeSeries {
		return nil, refuse(protocol.PlanningDiagnostic_UNSUPPORTED_FEATURE, "the provider does not rename a time-series collection"), nil
	}
	if refused := r.readByViews(model.Subject{Kind: model.KindCollection, Name: from}); refused != nil {
		return nil, refused, nil
	}
	operations := []model.Operation{{Op: model.OpRenameCollection, Collection: from, To: to,
		Expect: model.Expectation{UUID: observedUUID(before), Options: before.Options}}}
	modified, refused, err := modifications(to, before, after)
	if refused != nil || err != nil {
		return nil, refused, err
	}
	return append(operations, modified...), nil, nil
}

// observedUUID returns the UUID the server reported for a collection, or
// nil. A collection a reverse plan predicts has none, and neither has a
// time-series collection on 8.0: the operation then binds to the collection
// by the options it expects alone.
func observedUUID(observed model.Collection) []byte {
	if observed.Observed == nil {
		return nil
	}
	return observed.Observed.UUID
}

// gated marks an operation that sets what only a 9.0 server takes: the
// constraint validation level, its preparation flag and the errorAndLog
// validation action. 8.0.40 refuses each with BadValue or an unknown field.
func gated(o model.Operation) model.Operation {
	level := o.Body.Lookup("validationLevel")
	action := o.Body.Lookup("validationAction")
	_, prepares := o.Body.Lookup("prepareConstraintValidationLevel").BooleanOK()
	if prepares || level.Type == bson.TypeString && level.StringValue() == model.ValidationConstraint ||
		action.Type == bson.TypeString && action.StringValue() == model.ActionErrorAndLog {
		o.Expect.Server = model.ServerLine
	}
	return o
}

// levels reads the validation state of a projection.
type levels struct {
	validator, preAndPost bson.RawValue
	level, action         string
	prepared              bool
	size, max             bson.RawValue
	hasMax                bool
}

func readLevels(projection bson.Raw) levels {
	prepared, _ := projection.Lookup("prepareConstraintValidationLevel").BooleanOK()
	maxValue, hasMax := projection.Lookup("max"), false
	if _, err := projection.LookupErr("max"); err == nil {
		hasMax = true
	}
	return levels{
		validator: projection.Lookup("validator"), preAndPost: projection.Lookup("changeStreamPreAndPostImages"),
		level: projection.Lookup("validationLevel").StringValue(), action: projection.Lookup("validationAction").StringValue(),
		prepared: prepared, size: projection.Lookup("size"), max: maxValue, hasMax: hasMax,
	}
}

// modifications plans collMod steps for a change of the options collMod
// takes. Without the constraint level one command makes the change. The 9.0
// constraint level is entered and changed in stages the server enforces,
// measured on 9.0.9:
//
//   - constraint is reached only from strict, and only after collMod set
//     prepareConstraintValidationLevel: true, which a validator change
//     refuses while it is set;
//   - under constraint the validator cannot change, nor the action become
//     warn; the level can be lowered directly;
//   - a constraint upgrade that finds an invalid document fails and leaves
//     the collection strict and prepared.
//
// So a validator change under constraint lowers the level to strict, changes
// the validator, prepares and restores constraint: four commands, and between
// the first and the last the collection enforces the strict level only. The
// first step says so, and is destructive.
//
// Each step expects the options the steps before it leave, so a migration
// file whose run stopped part way refuses to run again from the start.
func modifications(name string, before, after model.Collection) ([]model.Operation, *refusal, error) {
	current, desired := readLevels(before.Project()), readLevels(after.Project())
	if current.hasMax && !desired.hasMax {
		return nil, refuse(protocol.PlanningDiagnostic_UNSUPPORTED_FEATURE,
			"collMod cannot remove a capped collection's max: cappedMax 0 stores 2147483647, measured on 8.0.40 and 9.0.9; "+
				"declare the max the collection keeps"), nil
	}
	base := otherSettings(current, desired)
	validator := bson.D{}
	if !equal(current.validator, desired.validator) {
		validator = bson.D{{Key: "validator", Value: desired.validator}}
	}
	action := bson.D{}
	if current.action != desired.action {
		action = bson.D{{Key: "validationAction", Value: desired.action}}
	}
	plan := collMods{name: name, uuid: observedUUID(before), was: before.Options, state: before.Options}
	constraint := model.ValidationConstraint
	switch {
	case current.level == constraint && desired.level == constraint && len(validator) != 0:
		plan.add(bson.D{{Key: "validationLevel", Value: model.ValidationStrict}}, true)
		plan.add(join(base, validator, action), false)
		plan.add(bson.D{{Key: "prepareConstraintValidationLevel", Value: true}}, false)
		plan.add(bson.D{{Key: "validationLevel", Value: constraint}}, false)
	case current.level == constraint && desired.level == constraint:
		plan.add(join(base, action), false)
	case current.level == constraint:
		plan.add(bson.D{{Key: "validationLevel", Value: desired.level}}, false)
		plan.add(join(base, validator, action), false)
	case desired.level == constraint:
		plan.toConstraint(current, base, validator, action)
	default:
		if current.prepared {
			plan.add(bson.D{{Key: "prepareConstraintValidationLevel", Value: false}}, false)
		}
		level := bson.D{}
		if current.level != desired.level {
			level = bson.D{{Key: "validationLevel", Value: desired.level}}
		}
		plan.add(join(base, validator, level, action), false)
	}
	return plan.operations, nil, nil
}

// otherSettings returns the collMod fields outside validation that change
// from current to desired.
func otherSettings(current, desired levels) bson.D {
	var base bson.D
	if !equal(current.preAndPost, desired.preAndPost) {
		base = append(base, bson.E{Key: "changeStreamPreAndPostImages", Value: desired.preAndPost})
	}
	if !equal(current.size, desired.size) {
		base = append(base, bson.E{Key: "cappedSize", Value: desired.size})
	}
	if desired.hasMax && !equal(current.max, desired.max) {
		base = append(base, bson.E{Key: "cappedMax", Value: desired.max})
	}
	return base
}

// toConstraint raises a collection below the constraint level to it:
// settings and strict first, then the preparation, then the level. A
// leftover preparation is cleared first when the validator changes, since
// a prepared collection refuses a validator change.
func (m *collMods) toConstraint(current levels, base, validator, action bson.D) {
	prepared := current.prepared
	if prepared && len(validator) != 0 {
		m.add(bson.D{{Key: "prepareConstraintValidationLevel", Value: false}}, false)
		prepared = false
	}
	level := bson.D{}
	if current.level != model.ValidationStrict {
		level = bson.D{{Key: "validationLevel", Value: model.ValidationStrict}}
	}
	m.add(join(base, validator, level, action), false)
	if !prepared {
		m.add(bson.D{{Key: "prepareConstraintValidationLevel", Value: true}}, false)
	}
	m.add(bson.D{{Key: "validationLevel", Value: model.ValidationConstraint}}, false)
}

// collMods collects the collMod commands of one collection change.
type collMods struct {
	name string
	uuid []byte
	was  bson.Raw
	// state is the options the collection holds once the commands so far
	// have run.
	state      bson.Raw
	operations []model.Operation
}

// add appends a collMod setting body, unless body is empty. gap marks the
// step that lowers the constraint level until a later step restores it.
func (m *collMods) add(body bson.D, gap bool) {
	if len(body) == 0 {
		return
	}
	set := marshal(body)
	m.operations = append(m.operations, gated(model.Operation{
		Op: model.OpModifyCollection, Collection: m.name, Body: set, Was: m.was, Gap: gap, Expect: model.Expectation{UUID: m.uuid, Options: m.state},
	}))
	m.state = model.CollectionAfter(m.state, set)
}

func join(parts ...bson.D) bson.D {
	var out bson.D
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func equal(a, b bson.RawValue) bool {
	return a.Type == b.Type && string(a.Value) == string(b.Value)
}

func marshal(d bson.D) bson.Raw {
	raw, err := bson.Marshal(d)
	if err != nil {
		panic("plan: marshaling a built document: " + err.Error())
	}
	return raw
}
