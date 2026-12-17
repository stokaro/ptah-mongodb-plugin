package model

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
)

// View is the state of one view: its options document as createView takes
// it and listCollections reports it, keys in the order written: viewOn, the
// pipeline and an optional collation.
type View struct {
	Options bson.Raw
}

// Payload returns the provider payload of v.
func (v View) Payload() ([]byte, error) {
	return codec.EncodePayload(bson.D{{Key: "options", Value: v.Options}})
}

// DecodeView reads a view payload and checks its shape: viewOn names a
// collection or view, pipeline is an array of stage documents, and a
// collation, when present, is a document.
func DecodeView(payload []byte) (View, error) {
	doc, err := codec.DecodePayload(payload)
	if err != nil {
		return View{}, fmt.Errorf("%w: %w", ErrPayload, err)
	}
	if err := onlyKeys(doc, "options"); err != nil {
		return View{}, err
	}
	options, err := requiredDocument(doc, "options")
	if err != nil {
		return View{}, err
	}
	view := View{Options: options}
	return view, view.validateShape()
}

func (v View) validateShape() error {
	viewOn, ok := lookup(v.Options, "viewOn")
	if !ok || viewOn.Type != bson.TypeString {
		return fmt.Errorf("%w: a view names its source collection or view in viewOn", ErrDeclaration)
	}
	if err := ValidateCollectionName(viewOn.StringValue()); err != nil {
		return fmt.Errorf("%w: viewOn: %w", ErrDeclaration, err)
	}
	pipeline, ok := lookup(v.Options, "pipeline")
	if !ok || pipeline.Type != bson.TypeArray {
		return fmt.Errorf("%w: a view's pipeline is an array of stages", ErrDeclaration)
	}
	stages, err := pipeline.Array().Values()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPayload, err)
	}
	for _, stage := range stages {
		if stage.Type != bson.TypeEmbeddedDocument {
			return fmt.Errorf("%w: every pipeline stage is a document", ErrDeclaration)
		}
	}
	for _, f := range elements(v.Options) {
		switch f.key {
		case "viewOn", "pipeline":
		case "collation":
			if f.value.Type != bson.TypeEmbeddedDocument {
				return fmt.Errorf("%w: collation is a document", ErrDeclaration)
			}
		default:
			return fmt.Errorf("%w: %q is not a view option", ErrDeclaration, f.key)
		}
	}
	return nil
}

// ValidateDeclaration refuses a declared view MongoDB would refuse.
func (v View) ValidateDeclaration() error {
	if _, err := ViewDependencies(v.Options); err != nil {
		return err
	}
	if collation, ok := lookup(v.Options, "collation"); ok {
		return validateCollation(collation.Document())
	}
	return nil
}

// Collation returns the view's collation, or nil. A view does not inherit
// the collation of its source: without one it uses the simple collation.
func (v View) Collation() bson.Raw {
	collation, ok := lookup(v.Options, "collation")
	if !ok {
		return nil
	}
	return collation.Document()
}

// Project returns the comparison projection of v: viewOn and the pipeline
// exactly, stage order and key order included, and the collation projected
// by ProjectCollation.
func (v View) Project() bson.Raw {
	viewOn, _ := lookup(v.Options, "viewOn")
	pipeline, _ := lookup(v.Options, "pipeline")
	fields := []field{{"pipeline", pipeline}, {"viewOn", viewOn}}
	if collation := ProjectCollation(v.Collation()); collation.Doc != nil {
		fields = append(fields, field{"collation", documentValue(collation.Doc)})
	}
	return sortedDocument(fields)
}
