package realtime

import (
	"fmt"
)

type protocolError struct {
	code      uint32
	message   string
	temporary bool
}

type incomingKind uint8

const (
	incomingReply incomingKind = iota
	incomingPublication
	incomingPing
	incomingUnsubscribe
)

type incomingMessage struct {
	kind incomingKind
	id   uint32
	err  *protocolError
	data []byte
	// offset is an incomingPublication's offset in the channel's stream, 0
	// when the channel keeps no stream position.
	offset uint64
	// channel, code and reason describe an incomingUnsubscribe.
	channel string
	code    uint32
	reason  string
	// expires and ttl are a connect, subscribe or renewal result's token
	// lifetime: the token must be renewed within ttl seconds.
	expires bool
	ttl     uint32
	// subscribed is a subscribe result's stream position and recovery
	// outcome.
	subscribed *subscribeResult
}

// streamPosition is a channel's stream position: the epoch names one run of
// the stream, and the offset counts publications within it.
type streamPosition struct {
	epoch  string
	offset uint64
}

// subscribeResult is what a SubscribeResult says about the channel's stream.
type subscribeResult struct {
	// position is nil when the channel keeps no stream position (no epoch).
	position *streamPosition
	// recovered reports that every publication missed since the position
	// the subscribe asked to recover from is in publications.
	recovered    bool
	publications []incomingMessage
}

func connectCommand(id uint32, token string) []byte {
	request := []byte(nil)
	if token != "" {
		request = appendStringField(request, 1, token)
	}
	return command(id, 4, request)
}

// subscribeCommand is Command.subscribe = 5: SubscribeRequest { channel = 1,
// token = 2, recover = 3, epoch = 6, offset = 7 }. With recover, the server
// returns the publications after that position when it still has them all.
func subscribeCommand(id uint32, channel, token string, recover *streamPosition) []byte {
	request := appendStringField(nil, 1, channel)
	if token != "" {
		request = appendStringField(request, 2, token)
	}
	if recover != nil {
		request = appendVarintField(request, 3, 1)
		request = appendStringField(request, 6, recover.epoch)
		request = appendVarintField(request, 7, recover.offset)
	}
	return command(id, 5, request)
}

// refreshCommand renews the connection token: Command.refresh = 14,
// RefreshRequest { token = 1 }.
func refreshCommand(id uint32, token string) []byte {
	return command(id, 14, appendStringField(nil, 1, token))
}

// subRefreshCommand renews a subscription token: Command.sub_refresh = 15,
// SubRefreshRequest { channel = 1, token = 2 }.
func subRefreshCommand(id uint32, channel, token string) []byte {
	request := appendStringField(nil, 1, channel)
	return command(id, 15, appendStringField(request, 2, token))
}

func pongCommand() []byte {
	return []byte{0}
}

func command(id uint32, field uint32, request []byte) []byte {
	message := appendVarintField(nil, 1, uint64(id))
	message = appendBytesField(message, field, request)
	out := appendVarint(nil, uint64(len(message)))
	return append(out, message...)
}

func decodeReplies(frame []byte) ([]incomingMessage, error) {
	if int64(len(frame)) > MaxRealtimeMessageBytes {
		return nil, fmt.Errorf("centrifugo protobuf message exceeds %d bytes", MaxRealtimeMessageBytes)
	}
	cursor := protoCursor{data: frame}
	var incoming []incomingMessage
	for cursor.remaining() > 0 {
		length, err := cursor.varint()
		if err != nil {
			return nil, err
		}
		if length > uint64(MaxRealtimeMessageBytes) {
			return nil, fmt.Errorf("centrifugo protobuf record exceeds %d bytes", MaxRealtimeMessageBytes)
		}
		reply, err := cursor.take(int(length))
		if err != nil {
			return nil, err
		}
		if err := decodeReply(reply, &incoming); err != nil {
			return nil, err
		}
	}
	return incoming, nil
}

func decodeReply(data []byte, incoming *[]incomingMessage) error {
	if len(data) == 0 {
		*incoming = append(*incoming, incomingMessage{kind: incomingPing})
		return nil
	}
	cursor := protoCursor{data: data}
	var id uint32
	var replyErr *protocolError
	var expires bool
	var ttl uint32
	var subscribed *subscribeResult
	sawPush := false
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return err
		}
		switch {
		case field == 1 && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return err
			}
			if value > uint64(^uint32(0)) {
				return fmt.Errorf("centrifugo reply id exceeds uint32")
			}
			id = uint32(value)
		case field == 2 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			replyErr, err = decodeProtocolError(value)
			if err != nil {
				return err
			}
		case field == 4 && wire == 2:
			sawPush = true
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			if err := decodePush(value, incoming); err != nil {
				return err
			}
		case (field == 5 || field == 6 || field == 14 || field == 15) && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			expires, ttl, err = decodeExpiry(value, field)
			if err != nil {
				return err
			}
			if field == 6 {
				subscribed, err = decodeSubscribeResult(value)
				if err != nil {
					return err
				}
			}
		default:
			if err := cursor.skip(wire); err != nil {
				return err
			}
		}
	}
	if id != 0 || replyErr != nil || !sawPush {
		*incoming = append(*incoming, incomingMessage{
			kind: incomingReply, id: id, err: replyErr, expires: expires, ttl: ttl, subscribed: subscribed,
		})
	}
	return nil
}

// decodeExpiry reads the token lifetime of a reply result: ConnectResult
// (Reply field 5) and RefreshResult (14) carry expires = 3 and ttl = 4,
// SubscribeResult (6) and SubRefreshResult (15) carry expires = 1 and ttl = 2.
func decodeExpiry(data []byte, resultField uint32) (bool, uint32, error) {
	expiresField, ttlField := uint32(1), uint32(2)
	if resultField == 5 || resultField == 14 {
		expiresField, ttlField = 3, 4
	}
	cursor := protoCursor{data: data}
	var expires bool
	var ttl uint32
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return false, 0, err
		}
		switch {
		case field == expiresField && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return false, 0, err
			}
			expires = value != 0
		case field == ttlField && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return false, 0, err
			}
			if value > uint64(^uint32(0)) {
				return false, 0, fmt.Errorf("centrifugo token ttl exceeds uint32")
			}
			ttl = uint32(value)
		default:
			if err := cursor.skip(wire); err != nil {
				return false, 0, err
			}
		}
	}
	return expires, ttl, nil
}

// decodeSubscribeResult reads SubscribeResult { epoch = 6, publications = 7,
// recovered = 8, offset = 9 }.
func decodeSubscribeResult(data []byte) (*subscribeResult, error) {
	cursor := protoCursor{data: data}
	result := &subscribeResult{}
	var epoch string
	var offset uint64
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return nil, err
		}
		switch {
		case field == 6 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return nil, err
			}
			epoch = string(value)
		case field == 7 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return nil, err
			}
			if err := decodePublication(value, &result.publications); err != nil {
				return nil, err
			}
		case field == 8 && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return nil, err
			}
			result.recovered = value != 0
		case field == 9 && wire == 0:
			offset, err = cursor.varint()
			if err != nil {
				return nil, err
			}
		default:
			if err := cursor.skip(wire); err != nil {
				return nil, err
			}
		}
	}
	if epoch != "" {
		result.position = &streamPosition{epoch: epoch, offset: offset}
	}
	return result, nil
}

func decodeProtocolError(data []byte) (*protocolError, error) {
	cursor := protoCursor{data: data}
	out := &protocolError{}
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return nil, err
		}
		switch {
		case field == 1 && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return nil, err
			}
			if value > uint64(^uint32(0)) {
				return nil, fmt.Errorf("centrifugo error code exceeds uint32")
			}
			out.code = uint32(value)
		case field == 2 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return nil, err
			}
			out.message = string(value)
		case field == 3 && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return nil, err
			}
			out.temporary = value != 0
		default:
			if err := cursor.skip(wire); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func decodePush(data []byte, incoming *[]incomingMessage) error {
	cursor := protoCursor{data: data}
	channel := ""
	var unsubscribe *incomingMessage
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return err
		}
		switch {
		case field == 2 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			channel = string(value)
		case field == 4 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			if err := decodePublication(value, incoming); err != nil {
				return err
			}
		case field == 7 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			unsubscribe, err = decodeUnsubscribe(value)
			if err != nil {
				return err
			}
		default:
			if err := cursor.skip(wire); err != nil {
				return err
			}
		}
	}
	if unsubscribe != nil {
		unsubscribe.channel = channel
		*incoming = append(*incoming, *unsubscribe)
	}
	return nil
}

// decodeUnsubscribe reads Unsubscribe { code = 2, reason = 3 }.
func decodeUnsubscribe(data []byte) (*incomingMessage, error) {
	cursor := protoCursor{data: data}
	message := &incomingMessage{kind: incomingUnsubscribe}
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return nil, err
		}
		switch {
		case field == 2 && wire == 0:
			value, err := cursor.varint()
			if err != nil {
				return nil, err
			}
			if value > uint64(^uint32(0)) {
				return nil, fmt.Errorf("centrifugo unsubscribe code exceeds uint32")
			}
			message.code = uint32(value)
		case field == 3 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return nil, err
			}
			message.reason = string(value)
		default:
			if err := cursor.skip(wire); err != nil {
				return nil, err
			}
		}
	}
	return message, nil
}

// decodePublication reads Publication { data = 4, offset = 6 }; one without
// a payload adds nothing.
func decodePublication(data []byte, incoming *[]incomingMessage) error {
	cursor := protoCursor{data: data}
	var payload []byte
	var offset uint64
	for cursor.remaining() > 0 {
		field, wire, err := cursor.key()
		if err != nil {
			return err
		}
		switch {
		case field == 4 && wire == 2:
			value, err := cursor.lengthDelimited()
			if err != nil {
				return err
			}
			payload = append([]byte{}, value...)
		case field == 6 && wire == 0:
			offset, err = cursor.varint()
			if err != nil {
				return err
			}
		default:
			if err := cursor.skip(wire); err != nil {
				return err
			}
		}
	}
	if payload != nil {
		*incoming = append(*incoming, incomingMessage{kind: incomingPublication, data: payload, offset: offset})
	}
	return nil
}

func appendVarintField(out []byte, field uint32, value uint64) []byte {
	out = appendVarint(out, uint64(field<<3))
	return appendVarint(out, value)
}

func appendStringField(out []byte, field uint32, value string) []byte {
	return appendBytesField(out, field, []byte(value))
}

func appendBytesField(out []byte, field uint32, value []byte) []byte {
	out = appendVarint(out, uint64(field<<3|2))
	out = appendVarint(out, uint64(len(value)))
	return append(out, value...)
}

func appendVarint(out []byte, value uint64) []byte {
	for value >= 0x80 {
		out = append(out, byte(value)|0x80)
		value >>= 7
	}
	return append(out, byte(value))
}

type protoCursor struct {
	data   []byte
	offset int
}

func (c *protoCursor) remaining() int {
	return len(c.data) - c.offset
}

func (c *protoCursor) varint() (uint64, error) {
	var value uint64
	for shift := 0; shift < 70; shift += 7 {
		if c.remaining() == 0 {
			return 0, fmt.Errorf("truncated centrifugo protobuf")
		}
		current := c.data[c.offset]
		c.offset++
		if shift == 63 && current > 1 {
			return 0, fmt.Errorf("centrifugo protobuf varint overflow")
		}
		value |= uint64(current&0x7f) << shift
		if current&0x80 == 0 {
			return value, nil
		}
	}
	return 0, fmt.Errorf("centrifugo protobuf varint overflow")
}

func (c *protoCursor) key() (uint32, byte, error) {
	key, err := c.varint()
	if err != nil {
		return 0, 0, err
	}
	field := uint32(key >> 3)
	if field == 0 {
		return 0, 0, fmt.Errorf("centrifugo protobuf field number is zero")
	}
	return field, byte(key & 7), nil
}

func (c *protoCursor) take(length int) ([]byte, error) {
	if length < 0 || c.offset+length > len(c.data) {
		return nil, fmt.Errorf("truncated centrifugo protobuf")
	}
	value := c.data[c.offset : c.offset+length]
	c.offset += length
	return value, nil
}

func (c *protoCursor) lengthDelimited() ([]byte, error) {
	length, err := c.varint()
	if err != nil {
		return nil, err
	}
	if length > uint64(MaxRealtimeMessageBytes) {
		return nil, fmt.Errorf("centrifugo protobuf field exceeds %d bytes", MaxRealtimeMessageBytes)
	}
	if length > uint64(c.remaining()) {
		return nil, fmt.Errorf("truncated centrifugo protobuf")
	}
	return c.take(int(length))
}

func (c *protoCursor) skip(wire byte) error {
	switch wire {
	case 0:
		_, err := c.varint()
		return err
	case 1:
		_, err := c.take(8)
		return err
	case 2:
		_, err := c.lengthDelimited()
		return err
	case 5:
		_, err := c.take(4)
		return err
	default:
		return fmt.Errorf("unsupported centrifugo protobuf wire type %d", wire)
	}
}
