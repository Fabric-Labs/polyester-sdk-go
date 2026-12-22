package connectx

// WireFormat selects Connect unary encoding. It does not apply to a request
// whose dry_run field is true, which is always sent as JSON: a backend that
// does not know the field refuses it in JSON, but drops it from a binary
// request and makes the write.
type WireFormat string

const (
	WireBinary WireFormat = "binary"
	WireJSON   WireFormat = "json"

	ProtocolVersion = "1"
	JSONContentType = "application/json"
	// ProtoContentType is the Connect unary binary media type.
	// Streaming envelopes use application/connect+proto instead.
	ProtoContentType = "application/proto"
)

// ContentType returns the Connect Content-Type header value.
func ContentType(wire WireFormat) string {
	if wire == WireJSON {
		return JSONContentType
	}
	return ProtoContentType
}

// Headers returns standard Connect client headers.
func Headers(wire WireFormat) map[string]string {
	return map[string]string{
		"Content-Type":             ContentType(wire),
		"Connect-Protocol-Version": ProtocolVersion,
	}
}
