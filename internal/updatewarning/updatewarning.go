// Package updatewarning logs, once per process, that a newer release of the
// SDK is available, when a Polyester answer says so.
//
// An environment answers with the Polyester-SDK-Latest header only while the
// SDK that called it is behind the environment's latest release. The first
// such answer logs one warning with slog.Default; every later one is quiet.
// Reading the header never changes an answer and never fails a call.
package updatewarning

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
)

// LatestHeader carries the environment's latest SDK release.
const LatestHeader = "Polyester-SDK-Latest"

// DisableEnv turns the warning off when set to 1 or true.
const DisableEnv = "POLYESTER_SDK_NO_UPDATE_WARNING"

// maxVersionLength bounds the header value a warning quotes.
const maxVersionLength = 64

const modulePath = "github.com/Fabric-Labs/polyester-sdk-go"

// warned is set once the process has logged its warning.
var warned atomic.Bool

// Note logs the warning when header names a release other than current and
// the process has not warned yet. current is this SDK's version.
func Note(header http.Header, current string) {
	if header == nil || warned.Load() {
		return
	}
	latest, ok := latestRelease(header.Get(LatestHeader))
	if !ok || latest == current || Disabled() {
		return
	}
	if !warned.CompareAndSwap(false, true) {
		return
	}
	slog.Default().Warn(Message(current, latest))
}

// Message is the warning for an SDK at current with latest available.
func Message(current, latest string) string {
	return "polyester-sdk " + current + " is outdated: " + latest +
		" is available. Update with: go get " + modulePath + "@" + latest
}

// Disabled reports whether DisableEnv turns the warning off.
func Disabled() bool {
	value := strings.TrimSpace(os.Getenv(DisableEnv))
	return value == "1" || strings.EqualFold(value, "true")
}

// latestRelease is the header's version when it is one a warning can quote:
// 1 to 64 printable ASCII characters, without spaces.
func latestRelease(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maxVersionLength {
		return "", false
	}
	for i := 0; i < len(value); i++ {
		if value[i] <= ' ' || value[i] > '~' {
			return "", false
		}
	}
	return value, true
}

// Reset forgets that the process warned. Tests only.
func Reset() {
	warned.Store(false)
}
