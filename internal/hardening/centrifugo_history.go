package hardening

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

// Recovery says how a channel with history answers a subscribe that asks to
// recover. The zero value answers as Centrifugo does: recovered, with every
// publication after the asked offset, when the epoch matches and the history
// still holds them all.
type Recovery struct {
	// Expired answers as a history that expired: never recovered.
	Expired bool
	// Overlap also returns this many publications at or before the asked
	// offset, ones the client delivered already.
	Overlap uint64
	// Filtered leaves out the last this many missed publications, as a
	// publication filter does, while the result's offset still covers them.
	Filtered uint64
	// IgnoreEpoch never compares epochs: it answers recovered from a stream
	// of another epoch.
	IgnoreEpoch bool
	// ExpiredWithPublications is not recovered, yet returns the publications
	// it has after the asked offset.
	ExpiredWithPublications bool
}

// SubscribeRequest is what one subscribe command asked for.
type SubscribeRequest struct {
	Channel string
	Recover bool
	Epoch   string
	Offset  uint64
}

type historyEntry struct {
	offset uint64
	data   []byte
}

// historyStream is one channel's stream: its epoch, top offset and history.
type historyStream struct {
	epoch    string
	top      uint64
	history  []historyEntry
	recovery Recovery
}

// CentrifugoHistory is a Centrifugo-shaped socket whose channels can keep a
// history with a stream position, as a Centrifugo namespace with history and
// recovery does. Each channel's latest connection receives its publications.
type CentrifugoHistory struct {
	*MockWSServer
	mu         sync.Mutex
	streams    map[string]*historyStream
	conns      map[string]chan []byte
	requests   []SubscribeRequest
	subscribed chan string
	// refuse picks the error a subscribe is refused with, if any.
	refuse func(channel string) (Refusal, bool)
	// silent connections are accepted but never confirmed.
	silent atomic.Bool
}

// SpawnCentrifugoHistory starts the server.
func SpawnCentrifugoHistory() *CentrifugoHistory {
	h := &CentrifugoHistory{
		streams:    map[string]*historyStream{},
		conns:      map[string]chan []byte{},
		subscribed: make(chan string, 64),
	}
	h.MockWSServer = spawnWS(nil, func(conn *wsconn.Conn, active, connects *atomic.Int64) {
		connects.Add(1)
		active.Add(1)
		defer active.Add(-1)
		h.serve(conn)
	})
	return h
}

func (h *CentrifugoHistory) serve(conn *wsconn.Conn) {
	if h.silent.Load() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}
	// Connect.
	if _, _, err := conn.ReadMessage(); err != nil {
		return
	}
	if err := conn.WriteMessage(wsconn.BinaryMessage, CentrifugoOKReply(1)); err != nil {
		return
	}
	// Subscribe: answer from the history and go live in one step, so a
	// publication is either answered or pushed.
	_, command, err := conn.ReadMessage()
	if err != nil {
		return
	}
	request := parseSubscribeRequest(command)
	frames := make(chan []byte, 1024)
	h.mu.Lock()
	h.requests = append(h.requests, request)
	if h.refuse != nil {
		if refusal, refused := h.refuse(request.Channel); refused {
			h.mu.Unlock()
			_ = conn.WriteMessage(wsconn.BinaryMessage, CentrifugoErrorReply(2, refusal))
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
	}
	reply := CentrifugoOKReply(2)
	if stream, ok := h.streams[request.Channel]; ok {
		reply = subscribeReply(2, stream, request)
	}
	h.conns[request.Channel] = frames
	h.mu.Unlock()
	if err := conn.WriteMessage(wsconn.BinaryMessage, reply); err != nil {
		return
	}
	h.subscribed <- request.Channel
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-closed:
			return
		case frame := <-frames:
			// A nil frame asks this connection to drop.
			if frame == nil {
				return
			}
			if err := conn.WriteMessage(wsconn.BinaryMessage, frame); err != nil {
				return
			}
		}
	}
}

// KeepHistory makes channel keep a history from now on, with a stream at
// epoch: its subscribe results carry the stream position, and a subscribe
// asking to recover is answered by recovery.
func (h *CentrifugoHistory) KeepHistory(channel, epoch string, recovery Recovery) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streams[channel] = &historyStream{epoch: epoch, recovery: recovery}
}

// RestartStream restarts channel's stream with a new epoch and an empty
// history, as Centrifugo does when it loses the stream.
func (h *CentrifugoHistory) RestartStream(channel, epoch string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	stream := h.streams[channel]
	stream.epoch, stream.top, stream.history = epoch, 0, nil
}

// Publish publishes data on channel's stream: it goes into the history at the
// next offset and to the channel's live connection, if any. It returns the
// offset.
func (h *CentrifugoHistory) Publish(channel string, data []byte) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	stream := h.streams[channel]
	stream.top++
	stream.history = append(stream.history, historyEntry{offset: stream.top, data: append([]byte{}, data...)})
	if frames, ok := h.conns[channel]; ok {
		frames <- CentrifugoPublicationAt(data, stream.top)
	}
	return stream.top
}

// Republish pushes the publication at offset of channel's history to its live
// connection again, as a duplicate.
func (h *CentrifugoHistory) Republish(channel string, offset uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, entry := range h.streams[channel].history {
		if entry.offset == offset {
			h.conns[channel] <- CentrifugoPublicationAt(entry.data, offset)
			return
		}
	}
	panic(fmt.Sprintf("hardening: offset %d not in %s history", offset, channel))
}

// DropConnection drops channel's live connection after the frames already
// pushed to it.
func (h *CentrifugoHistory) DropConnection(channel string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.conns[channel] <- nil
	delete(h.conns, channel)
}

// Refusal is the Centrifugo error a subscribe is answered with.
type Refusal struct {
	Code      uint32
	Temporary bool
}

// RefuseSubscribes refuses every later subscribe for which refuse says so,
// with a Centrifugo error reply of its refusal.
func (h *CentrifugoHistory) RefuseSubscribes(refuse func(channel string) (Refusal, bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuse = refuse
}

// StopConfirming accepts later connections but never confirms them.
func (h *CentrifugoHistory) StopConfirming() {
	h.silent.Store(true)
}

// SubscribeRequests returns every subscribe command so far, in arrival order.
func (h *CentrifugoHistory) SubscribeRequests() []SubscribeRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]SubscribeRequest(nil), h.requests...)
}

// AwaitSubscribed waits for the next subscribe, to channel.
func (h *CentrifugoHistory) AwaitSubscribed(t testing.TB, channel string) {
	t.Helper()
	select {
	case got := <-h.subscribed:
		if got != channel {
			t.Fatalf("subscribed to %s, want %s", got, channel)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s was not subscribed", channel)
	}
}

// parseSubscribeRequest reads Command { subscribe = 5 { channel = 1,
// recover = 3, epoch = 6, offset = 7 } } from a length-delimited frame.
func parseSubscribeRequest(frame []byte) SubscribeRequest {
	at := 0
	length := int(readVarint(frame, &at))
	var request SubscribeRequest
	for _, field := range protoFields(frame[at : at+length]) {
		if field.number != 5 {
			continue
		}
		for _, field := range protoFields(field.bytes) {
			switch field.number {
			case 1:
				request.Channel = string(field.bytes)
			case 3:
				request.Recover = field.value != 0
			case 6:
				request.Epoch = string(field.bytes)
			case 7:
				request.Offset = field.value
			}
		}
	}
	return request
}

type protoField struct {
	number uint64
	value  uint64
	bytes  []byte
}

func protoFields(data []byte) []protoField {
	var out []protoField
	for at := 0; at < len(data); {
		key := readVarint(data, &at)
		switch key & 7 {
		case 0:
			out = append(out, protoField{number: key >> 3, value: readVarint(data, &at)})
		case 2:
			length := int(readVarint(data, &at))
			out = append(out, protoField{number: key >> 3, bytes: data[at : at+length]})
			at += length
		default:
			panic(fmt.Sprintf("hardening: unexpected wire type %d", key&7))
		}
	}
	return out
}

func readVarint(data []byte, at *int) uint64 {
	var value uint64
	for shift := 0; ; shift += 7 {
		b := data[*at]
		*at++
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value
		}
	}
}

func appendVarintField(out []byte, field uint32, value uint64) []byte {
	out = appendVarint(out, uint64(field<<3))
	return appendVarint(out, value)
}

// subscribeReply encodes Reply { id, subscribe = 6 { recoverable = 3,
// epoch = 6, publications = 7, recovered = 8, offset = 9, positioned = 10,
// was_recovering = 12 } }.
func subscribeReply(id uint32, stream *historyStream, request SubscribeRequest) []byte {
	result := appendVarintField(nil, 3, 1)
	result = appendBytesField(result, 6, []byte(stream.epoch))
	if request.Recover {
		from := request.Offset
		if stream.recovery.Overlap > 0 {
			from -= min(from, stream.recovery.Overlap)
		}
		var missed []historyEntry
		for _, entry := range stream.history {
			if entry.offset > from {
				missed = append(missed, entry)
			}
		}
		// Every offset after the asked one is still in the history.
		complete := uint64(len(missed))+from == stream.top
		sameEpoch := request.Epoch == stream.epoch || stream.recovery.IgnoreEpoch
		recovery := stream.recovery
		recovered := !recovery.Expired && !recovery.ExpiredWithPublications && sameEpoch && complete
		returned := missed[:len(missed)-min(len(missed), int(recovery.Filtered))]
		if recovered || recovery.ExpiredWithPublications {
			for _, entry := range returned {
				result = appendBytesField(result, 7, publication(entry.data, entry.offset))
			}
		}
		if recovered {
			result = appendVarintField(result, 8, 1)
		}
	}
	result = appendVarintField(result, 9, stream.top)
	result = appendVarintField(result, 10, 1)
	if request.Recover {
		result = appendVarintField(result, 12, 1)
	}
	reply := appendVarintField(nil, 1, uint64(id))
	return lengthDelimit(appendBytesField(reply, 6, result))
}

// CentrifugoErrorReply encodes Reply { id, error = 2 { code = 1,
// message = 2, temporary = 3 } }.
func CentrifugoErrorReply(id uint32, refusal Refusal) []byte {
	protocolErr := appendVarintField(nil, 1, uint64(refusal.Code))
	protocolErr = appendBytesField(protocolErr, 2, []byte("refused"))
	if refusal.Temporary {
		protocolErr = appendVarintField(protocolErr, 3, 1)
	}
	reply := appendVarintField(nil, 1, uint64(id))
	return lengthDelimit(appendBytesField(reply, 2, protocolErr))
}

// publication encodes Publication { data = 4, offset = 6 }.
func publication(data []byte, offset uint64) []byte {
	out := appendBytesField(nil, 4, data)
	if offset != 0 {
		out = appendVarintField(out, 6, offset)
	}
	return out
}

// CentrifugoPublicationAt encodes a push of a publication with its stream
// offset: Reply.push.pub { data, offset }.
func CentrifugoPublicationAt(data []byte, offset uint64) []byte {
	push := appendBytesField(nil, 4, publication(data, offset))
	return lengthDelimit(appendBytesField(nil, 4, push))
}
