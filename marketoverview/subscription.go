package marketoverview

import (
	"context"
	"sync"
	"sync/atomic"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/callbackmark"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// Subscription is a merged market-overview stream.
//
// Delivery contract matches realtime.Subscription: a full consumer queue fails
// the subscription with QueueOverflowError instead of silently dropping rows.
// A subscription whose OnEvent receives every view is the exception until
// Updates() is called: nobody reads the queue then, so it keeps the newest
// views instead of failing.
type Subscription struct {
	updates   chan []models.MarketOverviewEntry
	stream    *realtime.SnapshotThenStream[models.MarketOverviewList, models.MarketOverviewList]
	closeOnce sync.Once
	done      chan struct{}
	closed    bool
	mu        sync.Mutex
	err       error
	onError   func(error)
	// onEvent: an OnEvent receives every view; read: Updates() was called.
	onEvent atomic.Bool
	read    atomic.Bool
}

// NewSubscription creates a managed market overview subscription.
func NewSubscription(stream *realtime.SnapshotThenStream[models.MarketOverviewList, models.MarketOverviewList]) *Subscription {
	sub := &Subscription{
		updates: make(chan []models.MarketOverviewEntry, 50),
		done:    make(chan struct{}),
		stream:  stream,
	}
	if stream != nil {
		go func() {
			select {
			case <-stream.Done():
				sub.closeUpdates()
			case <-sub.done:
			}
		}()
	}
	return sub
}

// Updates returns merged overview rows. From its first call, a full channel
// fails the subscription with a QueueOverflowError, OnEvent or not; before it,
// a subscription with an OnEvent keeps the newest views in it, so the first
// read starts from the oldest of those.
func (s *Subscription) Updates() <-chan []models.MarketOverviewEntry {
	s.read.Store(true)
	return s.updates
}

// SetOnEventSet records whether an OnEvent receives every view.
// CreateSubscription sets it from its options.
func (s *Subscription) SetOnEventSet(set bool) {
	s.onEvent.Store(set)
}

// Err returns the terminal subscription error, if any.
func (s *Subscription) Err() error {
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	if err == nil && s.stream != nil {
		return s.stream.Err()
	}
	return err
}

// SetOnError installs a callback for managed snapshot/stream and queue errors.
func (s *Subscription) SetOnError(callback func(error)) {
	s.mu.Lock()
	s.onError = callback
	err := s.err
	s.mu.Unlock()
	if s.stream != nil {
		s.stream.SetOnError(callback)
	}
	if err != nil {
		s.runCallback(func() { callErrorCallback(callback, err) })
	}
}

// RefreshSnapshot refetches the REST snapshot. A gap the stream reports
// meanwhile discards that snapshot: it then waits for the gap's refresh and
// returns nil once the subscription is ready with that newer snapshot. The
// wait lasts while gaps keep coming: bound it with ctx. Its callbacks run on
// the caller's goroutine before it returns, and Close does not wait for it.
// See realtime.SnapshotThenStream.RefreshSnapshot.
func (s *Subscription) RefreshSnapshot(ctx context.Context) error {
	return s.stream.RefreshSnapshot(ctx)
}

// Close stops the subscription.
func (s *Subscription) Close() {
	s.closeUpdates()
	if s.stream != nil {
		s.stream.Close()
	}
}

func (s *Subscription) closeUpdates() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closed = true
		close(s.updates)
		if s.done != nil {
			close(s.done)
		}
	})
}

// Enqueue publishes the current merged overview rows.
// Returns false and fails the subscription when the queue is full, unless
// OnEvent receives every view and Updates() has not been called: the oldest
// queued view then makes room.
func (s *Subscription) Enqueue(rows []models.MarketOverviewEntry) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	if s.onEvent.Load() && !s.read.Load() {
		for {
			select {
			case s.updates <- rows:
				s.mu.Unlock()
				return true
			default:
			}
			select {
			case <-s.updates:
			default:
			}
		}
	}
	select {
	case s.updates <- rows:
		s.mu.Unlock()
		return true
	default:
		if s.err == nil {
			s.err = &sdkerrors.QueueOverflowError{
				Msg: "market overview subscription queue full; consumer too slow",
			}
		}
		err := s.err
		callback := s.onError
		s.closed = true
		s.mu.Unlock()
		s.closeUpdates()
		if s.stream != nil {
			s.stream.Stop()
		}
		s.runCallback(func() { callErrorCallback(callback, err) })
		return false
	}
}

// runCallback runs fn as a callback of the stream, so a Close from inside it
// signals shutdown without waiting for the stream's worker.
func (s *Subscription) runCallback(fn func()) {
	if s.stream != nil {
		callbackmark.Run(s.stream, fn)
		return
	}
	fn()
}

func callErrorCallback(callback func(error), err error) {
	if callback == nil || err == nil {
		return
	}
	defer func() { _ = recover() }()
	callback(err)
}
