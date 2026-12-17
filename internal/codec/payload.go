package codec

import (
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// PayloadEncoding is the Envelope.encoding of every provider payload: the
// payload bytes are one BSON document.
const PayloadEncoding = "bson"

// Payload is the limit on a provider payload. It holds an authored document
// such as a validator inside a small wrapper, so it allows a little more than
// Authored.
var Payload = Limits{MaxBytes: MaxDocumentBytes + 64*1024, MaxDepth: MaxDepth + 8}

// EncodePayload writes doc as the bytes of a provider payload. The result
// passes DecodePayload.
func EncodePayload(doc bson.D) ([]byte, error) {
	raw, err := bson.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := Check(raw, Payload); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodePayload reads the bytes of a provider payload as one BSON document
// and checks it as Check does with the Payload limits. The result shares
// payload's bytes.
func DecodePayload(payload []byte) (bson.Raw, error) {
	doc := bson.Raw(payload)
	if err := Check(doc, Payload); err != nil {
		return nil, err
	}
	return doc, nil
}
