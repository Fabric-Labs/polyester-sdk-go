package realtime

import (
	"bytes"
	"testing"
)

func TestProtocolCommandsAreLengthDelimitedProtobuf(t *testing.T) {
	if got, want := connectCommand(1, ""), []byte{4, 8, 1, 34, 0}; !bytes.Equal(got, want) {
		t.Fatalf("connect command = %v, want %v", got, want)
	}
	if got, want := subscribeCommand(2, "x", "", nil), []byte{7, 8, 2, 42, 3, 10, 1, 'x'}; !bytes.Equal(got, want) {
		t.Fatalf("subscribe command = %v, want %v", got, want)
	}
	// Command{id:2, subscribe:{channel:"x", token:"t", recover:true, epoch:"e", offset:300}}
	recoverFrom := &streamPosition{epoch: "e", offset: 300}
	if got, want := subscribeCommand(2, "x", "t", recoverFrom), []byte{
		18, 8, 2, 42, 14, 10, 1, 'x', 18, 1, 't', 24, 1, 50, 1, 'e', 56, 0xac, 0x02,
	}; !bytes.Equal(got, want) {
		t.Fatalf("recovering subscribe command = %v, want %v", got, want)
	}
	// Offset 0 is still sent: the stream was empty at that epoch.
	if got, want := subscribeCommand(2, "x", "", &streamPosition{epoch: "e"}), []byte{
		14, 8, 2, 42, 10, 10, 1, 'x', 24, 1, 50, 1, 'e', 56, 0,
	}; !bytes.Equal(got, want) {
		t.Fatalf("recovering subscribe command from offset 0 = %v, want %v", got, want)
	}
	if got := pongCommand(); !bytes.Equal(got, []byte{0}) {
		t.Fatalf("pong command = %v", got)
	}
}

func TestDecodeRepliesHandlesAckPingAndPublicationBatch(t *testing.T) {
	frame := []byte{
		2, 8, 1,
		0,
		9, 34, 7, 34, 5, 34, 3, 1, 2, 3,
	}
	messages, err := decodeReplies(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 {
		t.Fatalf("got %d messages", len(messages))
	}
	if messages[0].kind != incomingReply || messages[0].id != 1 || messages[0].err != nil {
		t.Fatalf("unexpected ack: %#v", messages[0])
	}
	if messages[1].kind != incomingPing {
		t.Fatalf("unexpected ping: %#v", messages[1])
	}
	if messages[2].kind != incomingPublication || !bytes.Equal(messages[2].data, []byte{1, 2, 3}) {
		t.Fatalf("unexpected publication: %#v", messages[2])
	}
}

func TestDecodeRepliesRejectsTruncatedFrame(t *testing.T) {
	if _, err := decodeReplies([]byte{5, 8, 1}); err == nil {
		t.Fatal("expected truncated frame error")
	}
}

func TestDecodeRepliesRejectsDeclaredRecordAboveLimitWithoutAllocation(t *testing.T) {
	frame := appendVarint(nil, uint64(MaxRealtimeMessageBytes)+1)
	if _, err := decodeReplies(frame); err == nil {
		t.Fatal("expected oversized record error")
	}
}

func TestDecodeSubscribeResultPositionAndRecoveredPublications(t *testing.T) {
	// Reply{id:2, subscribe:{recoverable:true, epoch:"e", publications:[
	//   {data:"a", offset:4}, {data:"b", offset:5}], recovered:true, offset:5}}
	frame := []byte{
		27, 8, 2, 50, 23, 24, 1, 50, 1, 'e', 58, 5, 34, 1, 'a', 48, 4, 58, 5, 34, 1, 'b',
		48, 5, 64, 1, 72, 5,
	}
	incoming, err := decodeReplies(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(incoming) != 1 || incoming[0].kind != incomingReply || incoming[0].id != 2 {
		t.Fatalf("incoming = %+v", incoming)
	}
	result := incoming[0].subscribed
	if result == nil || result.position == nil || *result.position != (streamPosition{epoch: "e", offset: 5}) || !result.recovered {
		t.Fatalf("subscribe result = %+v", result)
	}
	if len(result.publications) != 2 ||
		string(result.publications[0].data) != "a" || result.publications[0].offset != 4 ||
		string(result.publications[1].data) != "b" || result.publications[1].offset != 5 {
		t.Fatalf("recovered publications = %+v", result.publications)
	}

	// A channel without history answers no epoch: no position to keep.
	incoming, err = decodeReplies([]byte{4, 8, 2, 50, 0})
	if err != nil {
		t.Fatal(err)
	}
	if result := incoming[0].subscribed; result == nil || result.position != nil || result.recovered {
		t.Fatalf("subscribe result without history = %+v", result)
	}

	// Reply{push:{pub:{data:"d", offset:7}}}
	incoming, err = decodeReplies([]byte{9, 34, 7, 34, 5, 34, 1, 'd', 48, 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(incoming) != 1 || incoming[0].kind != incomingPublication || string(incoming[0].data) != "d" || incoming[0].offset != 7 {
		t.Fatalf("publication = %+v", incoming)
	}
}
