package hardening

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/updatewarning"
)

// warningRecorder is a slog handler that keeps the messages of its warnings.
type warningRecorder struct {
	mu       *sync.Mutex
	messages *[]string
}

func (h warningRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h warningRecorder) Handle(_ context.Context, record slog.Record) error {
	if record.Level >= slog.LevelWarn {
		h.mu.Lock()
		*h.messages = append(*h.messages, record.Message)
		h.mu.Unlock()
	}
	return nil
}

func (h warningRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h warningRecorder) WithGroup(string) slog.Handler      { return h }

// CaptureUpdateWarnings starts t with no update warning logged in the process
// and slog.Default recording warnings, and returns what it recorded so far.
// Both are restored when t ends. Not for parallel tests.
func CaptureUpdateWarnings(t testing.TB) func() []string {
	t.Helper()
	t.Setenv(updatewarning.DisableEnv, "")
	updatewarning.Reset()
	previous := slog.Default()
	var mu sync.Mutex
	var messages []string
	slog.SetDefault(slog.New(warningRecorder{mu: &mu, messages: &messages}))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		updatewarning.Reset()
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), messages...)
	}
}
