package services

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
)

// flowListCall lists flows through one of the flow lists with a window,
// returning the request it sent (nil when it sent none) and its error.
type flowListCall func(t *testing.T, start, end time.Time) (proto.Message, error)

func flowListCalls() map[string]flowListCall {
	sent := func(captures chan proto.Message) proto.Message {
		select {
		case msg := <-captures:
			return msg
		default:
			return nil
		}
	}
	return map[string]flowListCall{
		"ListFlowsWith": func(t *testing.T, start, end time.Time) (proto.Message, error) {
			factory, captures := scopeCaptureFactory(t)
			_, err := NewLifecycleService(factory, nil, nil).ListFlowsWith(context.Background(), ListFlowsParams{StartTime: start, EndTime: end})
			return sent(captures), err
		},
		"ListAccountFlows": func(t *testing.T, start, end time.Time) (proto.Message, error) {
			factory, captures := scopeCaptureFactory(t)
			_, err := NewLifecycleService(factory, nil, nil).ListAccountFlows(context.Background(), ListAccountFlowsParams{StartTime: start, EndTime: end})
			return sent(captures), err
		},
		"AccountFlows": func(t *testing.T, start, end time.Time) (proto.Message, error) {
			factory, captures := scopeCaptureFactory(t)
			var err error
			for _, err = range NewLifecycleService(factory, nil, nil).AccountFlows(context.Background(), ListAccountFlowsParams{StartTime: start, EndTime: end}) {
				break
			}
			return sent(captures), err
		},
	}
}

// windowField reads start_ms or end_ms off a sent request; ok is false when
// the request leaves it out.
func windowField(msg proto.Message, name string) (ms uint64, ok bool) {
	m := msg.ProtoReflect()
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if !m.Has(fd) {
		return 0, false
	}
	return m.Get(fd).Uint(), true
}

// Each flow list sends its window as start_ms and end_ms, and leaves out a
// bound it was not given, for the server's default. Without a start the
// list has no lower bound in last-activity order and covers the 7 days
// before the end in started-at order. Without an end it ends now.
func TestFlowListsSendTheirWindow(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(31 * 24 * time.Hour)
	for name, call := range flowListCalls() {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name               string
				start, end         time.Time
				wantStart, wantEnd bool
			}{
				{name: "both", start: start, end: end, wantStart: true, wantEnd: true},
				{name: "start only", start: start, wantStart: true},
				{name: "end only", end: end, wantEnd: true},
				{name: "neither"},
			} {
				msg, _ := call(t, tc.start, tc.end)
				if msg == nil {
					t.Fatalf("%s: nothing sent", tc.name)
				}
				if got, ok := windowField(msg, "start_ms"); ok != tc.wantStart || (ok && got != uint64(tc.start.UnixMilli())) {
					t.Fatalf("%s: start_ms = %d (set %v), want %d (set %v)", tc.name, got, ok, tc.start.UnixMilli(), tc.wantStart)
				}
				if got, ok := windowField(msg, "end_ms"); ok != tc.wantEnd || (ok && got != uint64(tc.end.UnixMilli())) {
					t.Fatalf("%s: end_ms = %d (set %v), want %d (set %v)", tc.name, got, ok, tc.end.UnixMilli(), tc.wantEnd)
				}
			}
		})
	}
}

// A window longer than 31 days, an end before the start, or a bound at or
// before the Unix epoch is refused before sending.
func TestFlowListsRefuseABadWindowBeforeSending(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for name, call := range flowListCalls() {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				start, end time.Time
				code       string
			}{
				{name: "too long", start: start, end: start.Add(31*24*time.Hour + time.Millisecond), code: lifecyclev1.ErrorCode_ERROR_CODE_TIME_RANGE_TOO_LONG.String()},
				{name: "too long by far", start: time.UnixMilli(1), end: time.UnixMilli(1 << 62), code: lifecyclev1.ErrorCode_ERROR_CODE_TIME_RANGE_TOO_LONG.String()},
				{name: "end before start", start: start, end: start.Add(-time.Millisecond)},
				{name: "start at the epoch", start: time.UnixMilli(0)},
				{name: "end before the epoch", end: time.UnixMilli(-1)},
			} {
				msg, err := call(t, tc.start, tc.end)
				var validation *errors.ValidationError
				if !stderrors.As(err, &validation) || validation.Code != tc.code {
					t.Fatalf("%s: err = %T %v, want a *errors.ValidationError with code %q", tc.name, err, err, tc.code)
				}
				if msg != nil {
					t.Fatalf("%s: sent %v, want nothing sent", tc.name, msg)
				}
			}
		})
	}
}
