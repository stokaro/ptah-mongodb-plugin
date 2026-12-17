// Package migration reads and writes the provider's versioned migration
// files, the mongodb.json format: canonical Extended JSON v2 holding a
// format version, the provider's ID and an ordered list of units. A unit is
// a document operation an author writes (package docop) or a native unit a
// plan produced, written whole. The package runs nothing and reads no
// server; the backend serves it as SplitMigration and EncodeMigration.
//
// Split and Encode obey one law: the split of an encoded body holds the
// encoded units, equal and in order. Encode checks the law on its own output
// and refuses a unit that would not read back unchanged.
package migration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/docop"
)

const (
	// Extension is the format's file-name suffix after ".up." or ".down.".
	Extension = "mongodb.json"
	// FormatVersion is the only version of the format this provider reads
	// and writes.
	FormatVersion = 1
	// NativeOp is the op of a unit written whole: a native unit of another
	// kind than a document operation, such as a schema change a plan
	// produced.
	NativeOp = "native"
)

// fileLimits bound a whole file. Each unit is checked again against the
// payload limits, so a file holds several units of the largest size.
var fileLimits = codec.Limits{MaxBytes: 64 << 20, MaxDepth: codec.MaxDepth}

// fileKeys are the top-level keys of a file, in the order Encode writes them.
var fileKeys = []string{"formatVersion", "provider", "units"}

// unitError is a refusal of one unit's text.
type unitError struct {
	index  int
	reason string
}

func (e *unitError) Error() string { return e.reason }

// Split reads one body of the format into its units. Each unit runs outside
// any transaction, and its source is its text exactly as the body writes
// it. A body the format does not hold is refused whole, with the byte range
// of the unit at fault when one is. Each check assertion gets a verdict that
// refuses it: the format writes its assertions as assert units.
func Split(providerID string, request *protocol.SplitMigrationRequest) *protocol.MigrationSplit {
	result := &protocol.MigrationSplit{}
	for range request.GetAssertions() {
		result.Assertions = append(result.Assertions, &protocol.AssertionVerdict{
			Reason: "MongoDB runs no SQL check assertion; a " + Extension + " file asserts with an assert unit",
		})
	}
	body := request.GetBody()
	whole := func(reason string) *protocol.MigrationSplit {
		result.Refusal = &protocol.SplitRefusal{End: uint32(len(body)), Reason: reason} // #nosec G115 -- the host caps a body far below 4 GiB
		return result
	}
	if request.GetFormat() != Extension {
		return whole("MongoDB migrations are " + Extension + " files; the engine has no SQL form")
	}
	units, ranges, err := read(providerID, body)
	var failed *unitError
	switch {
	case errors.As(err, &failed):
		span := ranges[failed.index]
		result.Refusal = &protocol.SplitRefusal{Start: uint32(span[0]), End: uint32(span[1]), Reason: failed.reason} // #nosec G115 -- as above
		return result
	case err != nil:
		return whole(err.Error())
	}
	for i, unit := range units {
		result.Units = append(result.Units, &protocol.MigrationUnit{
			Native: unit, Source: body[ranges[i][0]:ranges[i][1]], Placement: protocol.MigrationUnit_OUTSIDE,
		})
	}
	return result
}

// read returns the native unit of each unit of body and the byte range of
// each unit's text, or an error. A *unitError names the unit at fault.
func read(providerID, body string) ([]*protocol.Envelope, [][2]int, error) {
	ranges, err := unitRanges(body)
	if err != nil {
		return nil, nil, err
	}
	doc, err := codec.ParseCanonical([]byte(body), fileLimits)
	if err != nil {
		for i, span := range ranges {
			if _, unitErr := codec.ParseCanonical([]byte(body[span[0]:span[1]]), fileLimits); unitErr != nil {
				return nil, ranges, &unitError{index: i, reason: textReason(unitErr)}
			}
		}
		return nil, ranges, errors.New(textReason(err))
	}
	elements, err := doc.Elements()
	if err != nil {
		return nil, ranges, errors.New("the body is not one document of the format")
	}
	for _, element := range elements {
		if !slices.Contains(fileKeys, element.Key()) {
			return nil, ranges, errors.New("the body holds a top-level field the format does not define; it holds formatVersion, provider and units")
		}
	}
	if version, ok := doc.Lookup("formatVersion").Int32OK(); !ok || version != FormatVersion {
		return nil, ranges, fmt.Errorf("the body names no format version this provider reads: it reads format version %d, written {\"$numberInt\": \"%d\"}", FormatVersion, FormatVersion)
	}
	if provider, ok := doc.Lookup("provider").StringValueOK(); !ok || provider != providerID {
		return nil, ranges, fmt.Errorf("the body names another provider; a %s file of this provider names %s", Extension, providerID)
	}
	array, ok := doc.Lookup("units").ArrayOK()
	if !ok {
		return nil, ranges, errors.New("the body holds its units as an array")
	}
	values, err := array.Values()
	if err != nil || len(values) != len(ranges) {
		return nil, ranges, errors.New("the body's units could not be read")
	}
	units := make([]*protocol.Envelope, 0, len(values))
	for i, value := range values {
		unit, err := readUnit(providerID, value)
		if err != nil {
			return nil, ranges, &unitError{index: i, reason: err.Error()}
		}
		units = append(units, unit)
	}
	return units, ranges, nil
}

// unitRanges returns the byte range of each element of the top-level units
// array. It reads JSON structure only; ParseCanonical reads the content.
func unitRanges(body string) ([][2]int, error) {
	invalid := errors.New("the body is not one JSON document of the format")
	decoder := json.NewDecoder(strings.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	var ranges [][2]int
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, invalid
		}
		if key != "units" {
			var skipped json.RawMessage
			if err := decoder.Decode(&skipped); err != nil {
				return nil, invalid
			}
			continue
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return nil, errors.New("the body holds its units as an array")
		}
		for decoder.More() {
			var unit json.RawMessage
			if err := decoder.Decode(&unit); err != nil {
				return nil, invalid
			}
			end := int(decoder.InputOffset())
			ranges = append(ranges, [2]int{end - len(unit), end})
		}
		if _, err := decoder.Token(); err != nil {
			return nil, invalid
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, invalid
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid
	}
	return ranges, nil
}

// textReason names what is wrong with the text of a body or a unit.
func textReason(err error) string {
	switch {
	case errors.Is(err, codec.ErrDuplicateKey):
		return "a key repeats in one document"
	case errors.Is(err, codec.ErrNotCanonical):
		return "the text is not canonical Extended JSON v2: every number names its type, as {\"$numberInt\": \"1\"}, and a date is {\"$date\": {\"$numberLong\": \"...\"}}"
	case errors.Is(err, codec.ErrTooLarge):
		return "the text is larger than the format holds"
	case errors.Is(err, codec.ErrTooDeep):
		return "the text is nested deeper than the format holds"
	case errors.Is(err, codec.ErrDeprecatedType):
		return "the text holds a BSON type MongoDB deprecated"
	default:
		return "the text is not one canonical Extended JSON v2 document"
	}
}

// readUnit reads one unit: a document operation, or a native unit written
// whole.
func readUnit(providerID string, value bson.RawValue) (*protocol.Envelope, error) {
	doc, ok := value.DocumentOK()
	if !ok {
		return nil, errors.New("a unit is a document")
	}
	op, _ := doc.Lookup("op").StringValueOK()
	switch {
	case op == NativeOp:
		return readNative(providerID, doc)
	case docop.IsOp(op):
		// Parse is the validation Execute runs on the unit's payload.
		operation, err := docop.Parse(doc)
		if err != nil {
			return nil, err
		}
		return docop.Envelope(providerID, operation)
	default:
		return nil, fmt.Errorf("the unit's op is none of insert, update, delete, assert, backfill and %s", NativeOp)
	}
}

// Encode returns the body of a file holding units, in order, or a refusal
// that names the unit the format cannot hold, or none when the refusal is of
// the request as a whole. A document operation is written as its own op; any
// other native unit of this provider is written whole, with its payload as
// canonical Extended JSON. The body is the same for the same units.
func Encode(providerID string, units []*protocol.Unit) (string, *protocol.MigrationEncodeRefusal) {
	texts := make([]string, 0, len(units))
	for _, unit := range units {
		text, err := encodeUnit(providerID, unit)
		if err != nil {
			return "", &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: err.Error()}
		}
		texts = append(texts, text)
	}
	var body strings.Builder
	provider, err := json.Marshal(providerID)
	if err != nil {
		return "", &protocol.MigrationEncodeRefusal{Reason: "the provider's ID cannot be written"}
	}
	fmt.Fprintf(&body, "{\n  \"formatVersion\": {\"$numberInt\": \"%d\"},\n  \"provider\": %s,\n  \"units\": [", FormatVersion, provider)
	for i, text := range texts {
		if i > 0 {
			body.WriteString(",")
		}
		body.WriteString("\n    ")
		body.WriteString(text)
	}
	if len(texts) > 0 {
		body.WriteString("\n  ")
	}
	body.WriteString("]\n}\n")
	if refusal := readBack(providerID, body.String(), units); refusal != nil {
		return "", refusal
	}
	return body.String(), nil
}

// readBack splits body and refuses the first unit that does not read back
// equal to the unit it encodes.
func readBack(providerID, body string, units []*protocol.Unit) *protocol.MigrationEncodeRefusal {
	read, _, err := read(providerID, body)
	var failed *unitError
	switch {
	case errors.As(err, &failed):
		return &protocol.MigrationEncodeRefusal{ChangeId: units[failed.index].GetChangeId(), Reason: "the unit does not read back from the format: " + failed.reason}
	case err != nil:
		return &protocol.MigrationEncodeRefusal{Reason: "the file does not read back: " + err.Error()}
	}
	for i, unit := range units {
		if !proto.Equal(read[i], unit.GetNative()) {
			return &protocol.MigrationEncodeRefusal{ChangeId: unit.GetChangeId(), Reason: "the unit does not read back unchanged from the format"}
		}
	}
	return nil
}

// encodeUnit returns the text of one unit.
func encodeUnit(providerID string, unit *protocol.Unit) (string, error) {
	native := unit.GetNative()
	if native == nil {
		return "", errors.New("the format holds native units; MongoDB runs no SQL")
	}
	if native.GetProviderId() != providerID {
		return "", errors.New("the unit belongs to another provider")
	}
	if native.GetEncoding() != codec.PayloadEncoding {
		return "", errors.New("the unit's payload is not one BSON document")
	}
	var payload []byte
	if native.GetKind() == docop.Kind {
		if _, err := docop.FromEnvelope(providerID, native); err != nil {
			return "", err
		}
		payload = native.GetPayload()
	} else {
		doc, err := nativeDocument(native)
		if err != nil {
			return "", err
		}
		if payload, err = bson.Marshal(doc); err != nil {
			return "", errors.New("the unit cannot be written as one document")
		}
	}
	text, err := codec.FormatCanonical(payload)
	if err != nil {
		return "", errors.New("the unit cannot be written as canonical Extended JSON")
	}
	return string(bytes.TrimSpace(text)), nil
}
