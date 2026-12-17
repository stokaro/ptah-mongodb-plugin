package model

import (
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Dependencies are the namespaces a view reads: its viewOn and every
// collection or view a stage of its pipeline, or of a nested pipeline, reads.
type Dependencies struct {
	// Names lists each namespace once, in the order the definition first
	// names it.
	Names []string
	// Complete is false when a stage the provider does not know could read a
	// namespace, or a stage reads one in another database: Names then may
	// leave a dependency out, and nothing may be dropped on its strength.
	Complete bool
}

// writingStages write to a namespace. A view definition cannot hold one, at
// any depth.
var writingStages = []string{"$out", "$merge"}

// readingStages read nothing but the documents in front of them.
var readingStages = []string{
	"$addFields", "$bucket", "$bucketAuto", "$count", "$densify", "$documents", "$fill", "$geoNear", "$group", "$limit",
	"$match", "$project", "$redact", "$replaceRoot", "$replaceWith", "$sample", "$set", "$setWindowFields", "$skip", "$sort",
	"$sortByCount", "$unset", "$unwind",
}

// ViewDependencies returns the namespaces a view definition reads. It refuses
// a definition with a stage that writes, which MongoDB refuses in a view and
// which belongs to authored data work, not to a schema.
func ViewDependencies(options bson.Raw) (Dependencies, error) {
	deps := Dependencies{Complete: true}
	if viewOn, ok := lookup(options, "viewOn"); ok && viewOn.Type == bson.TypeString {
		deps.add(viewOn.StringValue())
	}
	pipeline, ok := lookup(options, "pipeline")
	if !ok || pipeline.Type != bson.TypeArray {
		return deps, nil
	}
	if err := deps.pipeline(pipeline.Array(), "pipeline"); err != nil {
		return Dependencies{}, err
	}
	return deps, nil
}

func (d *Dependencies) add(name string) {
	if !slices.Contains(d.Names, name) {
		d.Names = append(d.Names, name)
	}
}

func (d *Dependencies) pipeline(stages bson.RawArray, at string) error {
	values, err := stages.Values()
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrPayload, at, err)
	}
	for i, stage := range values {
		doc, ok := stage.DocumentOK()
		if !ok {
			return fmt.Errorf("%w: %s[%d] is not a document", ErrDeclaration, at, i)
		}
		for _, f := range elements(doc) {
			if err := d.stage(f, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Dependencies) stage(f field, at string) error {
	switch {
	case slices.Contains(writingStages, f.key):
		return fmt.Errorf("%w: %s: a view cannot hold the stage %s, which writes; materializing data belongs to an authored data operation",
			ErrDeclaration, at, f.key)
	case slices.Contains(readingStages, f.key):
		return nil
	}
	switch f.key {
	case "$lookup", "$graphLookup":
		spec, ok := f.value.DocumentOK()
		if !ok {
			d.Complete = false
			return nil
		}
		d.from(spec)
		if nested, ok := lookup(spec, "pipeline"); ok && nested.Type == bson.TypeArray {
			return d.pipeline(nested.Array(), at+"."+f.key+".pipeline")
		}
	case "$unionWith":
		if f.value.Type == bson.TypeString {
			d.add(f.value.StringValue())
			return nil
		}
		spec, ok := f.value.DocumentOK()
		if !ok {
			d.Complete = false
			return nil
		}
		if coll, ok := lookup(spec, "coll"); ok {
			d.name(coll)
		}
		if nested, ok := lookup(spec, "pipeline"); ok && nested.Type == bson.TypeArray {
			return d.pipeline(nested.Array(), at+".$unionWith.pipeline")
		}
	case "$facet":
		spec, ok := f.value.DocumentOK()
		if !ok {
			d.Complete = false
			return nil
		}
		for _, facet := range elements(spec) {
			if facet.value.Type == bson.TypeArray {
				if err := d.pipeline(facet.value.Array(), at+".$facet."+facet.key); err != nil {
					return err
				}
			}
		}
	default:
		// A stage the provider does not know may read a namespace, so the
		// dependencies it reports are no longer the whole set.
		d.Complete = false
	}
	return nil
}

// from records the namespace of a $lookup or $graphLookup: a name in this
// database, or a {db, coll} document naming one elsewhere, which leaves the
// set incomplete.
func (d *Dependencies) from(spec bson.Raw) {
	if from, ok := lookup(spec, "from"); ok {
		d.name(from)
	}
}

func (d *Dependencies) name(v bson.RawValue) {
	if v.Type == bson.TypeString {
		d.add(v.StringValue())
		return
	}
	d.Complete = false
}
