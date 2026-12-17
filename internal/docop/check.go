package docop

import (
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// pipelineStages are the stages an update pipeline may hold: the ones
// MongoDB accepts in an update, none of which writes elsewhere.
var pipelineStages = []string{"$addFields", "$set", "$project", "$unset", "$replaceRoot", "$replaceWith"}

// serverCode are the operators that run JavaScript on the server.
var serverCode = []string{"$where", "$function", "$accumulator"}

// writesElsewhere are the stages that write a pipeline's result to another
// collection.
var writesElsewhere = []string{"$out", "$merge"}

// readUpdate reads an update: a document of update operators, or a pipeline
// of the stages an update accepts. A document without operators would
// replace each matching document, which is not an update.
func (o *Operation) readUpdate(values map[string]bson.RawValue) error {
	update, set := values["update"]
	if !set {
		return fmt.Errorf("%w: %s holds its update", ErrOperation, o.Op.named())
	}
	switch update.Type {
	case bson.TypeEmbeddedDocument:
		elements, err := update.Document().Elements()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOperation, err)
		}
		if len(elements) == 0 {
			return fmt.Errorf("%w: an update document sets something", ErrOperation)
		}
		for _, element := range elements {
			if !strings.HasPrefix(element.Key(), "$") {
				return fmt.Errorf("%w: an update document holds update operators such as $set only; a document without them would replace each match", ErrOperation)
			}
		}
	case bson.TypeArray:
		if err := checkPipeline(update.Array()); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: an update is a document of update operators or an array of pipeline stages", ErrOperation)
	}
	if err := refuseJavaScript(update); err != nil {
		return err
	}
	o.Update = update
	return nil
}

func checkPipeline(pipeline bson.RawArray) error {
	stages, err := pipeline.Values()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOperation, err)
	}
	if len(stages) == 0 {
		return fmt.Errorf("%w: an update pipeline holds at least one stage", ErrOperation)
	}
	for _, stage := range stages {
		doc, ok := stage.DocumentOK()
		if !ok {
			return fmt.Errorf("%w: every stage of an update pipeline is a document", ErrOperation)
		}
		elements, err := doc.Elements()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOperation, err)
		}
		if len(elements) != 1 {
			return fmt.Errorf("%w: every stage of an update pipeline names one stage", ErrOperation)
		}
		name := elements[0].Key()
		if slices.Contains(writesElsewhere, name) {
			return fmt.Errorf("%w: an update pipeline does not write elsewhere: $out and $merge are refused", ErrOperation)
		}
		if !slices.Contains(pipelineStages, name) {
			return fmt.Errorf("%w: an update pipeline holds only %s stages", ErrOperation, strings.Join(pipelineStages, ", "))
		}
	}
	return nil
}

// refuseJavaScript refuses a value that runs JavaScript on the server or
// carries it: the $where, $function and $accumulator operators, anywhere,
// and a value of the JavaScript type. It also refuses $out and $merge
// anywhere, so no nested pipeline writes elsewhere either.
func refuseJavaScript(value bson.RawValue) error {
	switch value.Type {
	case bson.TypeJavaScript, bson.TypeCodeWithScope:
		return fmt.Errorf("%w: an operation carries no JavaScript", ErrOperation)
	case bson.TypeEmbeddedDocument:
		elements, err := value.Document().Elements()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOperation, err)
		}
		for _, element := range elements {
			if slices.Contains(serverCode, element.Key()) {
				return fmt.Errorf("%w: an operation runs no JavaScript on the server: $where, $function and $accumulator are refused", ErrOperation)
			}
			if slices.Contains(writesElsewhere, element.Key()) {
				return fmt.Errorf("%w: an operation does not write elsewhere: $out and $merge are refused", ErrOperation)
			}
			if err := refuseJavaScript(element.Value()); err != nil {
				return err
			}
		}
	case bson.TypeArray:
		items, err := value.Array().Values()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOperation, err)
		}
		for _, item := range items {
			if err := refuseJavaScript(item); err != nil {
				return err
			}
		}
	}
	return nil
}
