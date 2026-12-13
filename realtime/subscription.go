package realtime

import (
	"sync"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/callbackmark"
)

// EventKind says what an Event carries.
type EventKind uint8

const (
	// EventPublication carries one decoded publication in Event.Publication.
	EventPublication EventKind = iota
	// EventDisconnected reports a lost connection, right after the last
	// publication received before it. The subscription stays open and
	// reconnects; Event.Err says why it dropped.
	EventDisconnected
	// EventResumed reports the subscription back after an EventDisconnected,
	// or after a subscription the server ended and the SDK resumed. See
	// Event.Recovered.
	EventResumed
)

// Event is one item of a Centrifugo subscription, in stream order: a
// publication, or a change of the connection carrying it.
//
// A dropped connection yields EventDisconnected right after the last
// publication received before the drop. The subscription reconnects by itself
// and asks the server for every publication it missed, then yields one
// EventResumed. With Recovered true, the missed publications came first, in
// order, so the stream has no gap. With Recovered false, publications may have
// been missed: reload any state built from the stream.
type Event[T any] struct {
	Kind EventKind
	// Publication is set on EventPublication.
	Publication T
	// Recovered is set on EventResumed: every publication missed meanwhile
	// was delivered before it, and none twice. False when the server could
	// not return them (its history expired, or the stream restarted with a
	// new epoch), the channel keeps no history, or they did not fit in the
	// subscription's free queue space, which must also hold this marker: a
	// gap.
	Recovered bool
	// Err is set on EventDisconnected: why the connection dropped.
	Err error
}

// Subscription delivers decoded realtime items: Event values for a
// Centrifugo subscription, OrderStreamEvent values for the order stream.
//
// Delivery contract: the queue is bounded. If the consumer cannot keep up,
// enqueue fails the subscription with QueueOverflowError instead of silently
// dropping updates.
//
// Close cancels the subscription context and waits until the run loop has
// fully stopped (websocket teardown included). Close called from the
// subscription's run goroutine (the decoder or the SetOnError callback it
// calls), from the SetOnError callback a token renewal failure calls, or from
// an order stream's SetOnError callback only signals shutdown and returns, as
// the managed streams' Close does. An order stream's Done closes, and its
// Close returns, only once every SetOnError callback it started has returned.
type Subscription[T any] struct {
	ch         chan T
	done       chan struct{}
	closeOnce  sync.Once
	finishOnce sync.Once
	closed     bool
	finished   bool
	mu         sync.Mutex
	cancel     func()
	err        error
	onError    func(error)
	// untrack removes the subscription from its client's tracked set; it
	// runs once the subscription has finished, and on Close.
	untrack func()
}

func newSubscription[T any](maxQueue int, cancel func()) *Subscription[T] {
	if maxQueue <= 0 {
		maxQueue = 1000
	}
	return &Subscription[T]{
		ch:     make(chan T, maxQueue),
		done:   make(chan struct{}),
		cancel: cancel,
	}
}

// Messages returns the channel of items. It closes when the subscription ends.
func (s *Subscription[T]) Messages() <-chan T {
	return s.ch
}

// Done signals when the subscription has fully stopped.
func (s *Subscription[T]) Done() <-chan struct{} {
	return s.done
}

// Err returns the terminal subscription error, if any.
// A non-nil QueueOverflowError means updates were not silently dropped —
// the subscription was failed instead.
func (s *Subscription[T]) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close cancels the subscription and waits for the run loop to exit.
//
// Called from the run loop's goroutine (the decoder, or the SetOnError
// callback the run loop calls) or from the SetOnError callback a token
// renewal failure calls, on a goroutine the run loop waits for, it only
// signals shutdown and returns: waiting could never end. The run loop exits
// once the callback returns. A Close from an order stream's SetOnError
// callback, which that stream's Done waits for, also only signals shutdown
// and returns. Every other Close waits for the run loop, and for an order
// stream's running SetOnError callbacks, a Close from SetOnError's immediate
// call on the caller's goroutine included.
func (s *Subscription[T]) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		cancel := s.cancel
		untrack := s.untrack
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if untrack != nil {
			untrack()
		}
	})
	if callbackmark.Active(s) {
		return
	}
	<-s.done
}

// markFinished is called by the subscription goroutine when it exits. The
// client lets go of the subscription before Done closes.
func (s *Subscription[T]) markFinished() {
	s.finishOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.finished = true
		untrack := s.untrack
		s.mu.Unlock()
		if untrack != nil {
			untrack()
		}
		close(s.done)
	})
}

// setUntrack sets how the subscription leaves its client's tracked set, and
// leaves it at once when it has already finished.
func (s *Subscription[T]) setUntrack(untrack func()) {
	s.mu.Lock()
	finished := s.finished
	if !finished {
		s.untrack = untrack
	}
	s.mu.Unlock()
	if finished {
		untrack()
	}
}

func (s *Subscription[T]) failLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.closed = true
}

func (s *Subscription[T]) fail(err error) {
	s.mu.Lock()
	s.failLocked(err)
	callback := s.onError
	s.mu.Unlock()
	s.callError(callback, err)
}

// SetOnError installs a callback for background transport and terminal stream
// errors. Callback panics are isolated from the subscription worker.
func (s *Subscription[T]) SetOnError(callback func(error)) {
	s.mu.Lock()
	s.onError = callback
	err := s.err
	s.mu.Unlock()
	if callback != nil && err != nil {
		// Runs on the caller's goroutine, unmarked: a Close from it waits
		// unless the caller is itself running a callback of this subscription.
		callErrorCallback(callback, err)
	}
}

func (s *Subscription[T]) notifyError(err error) {
	s.mu.Lock()
	callback := s.onError
	s.mu.Unlock()
	s.callError(callback, err)
}

// callError runs an error callback the run loop or its token renewer calls as
// a callback of this subscription (internal/callbackmark): a Close called from
// inside it signals shutdown and returns without waiting. The run loop is
// already marked; the token renewer's goroutine, which the run loop waits for
// when it stops, is not.
func (s *Subscription[T]) callError(callback func(error), err error) {
	if callback == nil || err == nil {
		return
	}
	callbackmark.Run(s, func() { callErrorCallback(callback, err) })
}

func callErrorCallback(callback func(error), err error) {
	if callback == nil || err == nil {
		return
	}
	defer func() { _ = recover() }()
	callback(err)
}

// room is how many more items the queue holds now; a reader only adds to it.
func (s *Subscription[T]) room() int {
	return cap(s.ch) - len(s.ch)
}

// enqueue delivers an item or fails the subscription on overflow.
// Returns true when the item was queued. On overflow it records
// QueueOverflowError, closes the subscription, and returns false.
func (s *Subscription[T]) enqueue(item T) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	select {
	case s.ch <- item:
		s.mu.Unlock()
		return true
	default:
		err := &sdkerrors.QueueOverflowError{
			Msg: "realtime subscription queue full; consumer too slow",
		}
		s.failLocked(err)
		cancel := s.cancel
		callback := s.onError
		s.mu.Unlock()
		s.callError(callback, err)
		if cancel != nil {
			cancel()
		}
		return false
	}
}
