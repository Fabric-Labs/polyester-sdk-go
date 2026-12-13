package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/unpublished"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// protoJSONCodec is connect's ProtoJSON codec (connect.WithProtoJSON), except
// that an answer naming an enum value of internal/unpublished reads it by its
// number: the generated parse, which discards unknown enum names, would drop
// it.
type protoJSONCodec struct{}

func (protoJSONCodec) Name() string { return "json" }

func (protoJSONCodec) IsBinary() bool { return false }

func (protoJSONCodec) Marshal(message any) ([]byte, error) {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("%T doesn't implement proto.Message", message)
	}
	return protojson.MarshalOptions{}.Marshal(protoMessage)
}

func (c protoJSONCodec) MarshalStable(message any) ([]byte, error) {
	messageJSON, err := c.Marshal(message)
	if err != nil {
		return nil, err
	}
	compacted := bytes.NewBuffer(messageJSON[:0])
	if err := json.Compact(compacted, messageJSON); err != nil {
		return nil, err
	}
	return compacted.Bytes(), nil
}

func (protoJSONCodec) Unmarshal(binary []byte, message any) error {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return fmt.Errorf("%T doesn't implement proto.Message", message)
	}
	if len(binary) == 0 {
		return errors.New("zero-length payload is not a valid JSON object")
	}
	if rewritten := unpublished.JSONWithEnumNumbers(binary); rewritten != nil {
		binary = rewritten
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(binary, protoMessage); err != nil {
		return fmt.Errorf("unmarshal into %T: %w", message, err)
	}
	return nil
}
