package hardening

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
)

// MapHostsToLoopback has net.DefaultResolver, which every dialer without a
// Resolver of its own uses, answer each of hosts with 127.0.0.1 and any
// other name as unknown, asking no DNS server, until the test ends. Not for
// parallel tests: it replaces net.DefaultResolver.
func MapHostsToLoopback(t testing.TB, hosts ...string) {
	t.Helper()
	known := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		known[strings.ToLower(strings.TrimSuffix(host, "."))] = true
	}
	base := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = base })
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go answerDNS(server, known)
			return client, nil
		},
	}
}

// answerDNS answers the DNS queries that arrive on conn, which the resolver
// frames as over TCP: each message after its two-byte length.
func answerDNS(conn net.Conn, known map[string]bool) {
	defer func() { _ = conn.Close() }()
	for {
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		reply := dnsReply(query, known)
		if reply == nil {
			return
		}
		framed := binary.BigEndian.AppendUint16(nil, uint16(len(reply)))
		if _, err := conn.Write(append(framed, reply...)); err != nil {
			return
		}
	}
}

// dnsReply answers query's one question: an A record of 127.0.0.1 for a
// known name, no record of another type for it, and NXDOMAIN for any other
// name. nil for a query it can't read.
func dnsReply(query []byte, known map[string]bool) []byte {
	const headerLen = 12
	if len(query) < headerLen {
		return nil
	}
	var labels []string
	i := headerLen
	for {
		if i >= len(query) {
			return nil
		}
		n := int(query[i])
		i++
		if n == 0 {
			break
		}
		if n&0xC0 != 0 || i+n > len(query) {
			return nil
		}
		labels = append(labels, string(query[i:i+n]))
		i += n
	}
	if i+4 > len(query) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(query[i:])
	question := query[headerLen : i+4]
	name := strings.ToLower(strings.Join(labels, "."))

	// A response, authoritative, recursion available, and the query's
	// recursion desired bit.
	flags := uint16(0x8000|0x0400|0x0080) | uint16(query[2]&0x01)<<8
	answers := uint16(0)
	switch {
	case !known[name]:
		flags |= 3 // NXDOMAIN
	case qtype == 1: // A
		answers = 1
	}
	reply := make([]byte, 0, headerLen+len(question)+16)
	reply = append(reply, query[0], query[1])
	reply = binary.BigEndian.AppendUint16(reply, flags)
	reply = binary.BigEndian.AppendUint16(reply, 1) // questions
	reply = binary.BigEndian.AppendUint16(reply, answers)
	reply = binary.BigEndian.AppendUint16(reply, 0) // authorities
	reply = binary.BigEndian.AppendUint16(reply, 0) // additionals
	reply = append(reply, question...)
	if answers == 1 {
		// The question's name, type A, class IN, a TTL of 60s, 127.0.0.1.
		reply = append(reply, 0xC0, headerLen, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 127, 0, 0, 1)
	}
	return reply
}
