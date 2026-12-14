package useragent

import (
	"net/http"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/updatewarning"
)

// SDKHeader names this SDK's language and version on every request to
// Polyester, as "go/<version>": the version String carries.
const SDKHeader = "Polyester-SDK"

// LatestHeader is the latest SDK release an environment offers. It is on an
// answer only while this SDK is behind that release.
const LatestHeader = updatewarning.LatestHeader

// NoUpdateWarningEnv turns the update warning off when set to 1 or true.
const NoUpdateWarningEnv = updatewarning.DisableEnv

// Version is this SDK's version as String carries it, or "unknown" when the
// build records none (a build of the SDK itself, outside a module).
func Version() string {
	if version := moduleVersion(); version != "" {
		return version
	}
	return "unknown"
}

// SDK is the value of SDKHeader: "go/" and Version.
func SDK() string {
	return "go/" + Version()
}

// SetHeaders sets User-Agent and SDKHeader on header where they are unset.
func SetHeaders(header http.Header) {
	if header.Get(Header) == "" {
		header.Set(Header, String())
	}
	if header.Get(SDKHeader) == "" {
		header.Set(SDKHeader, SDK())
	}
}

// NoteResponse logs, once per process, that a newer SDK release is
// available when header carries LatestHeader. It never changes header.
func NoteResponse(header http.Header) {
	updatewarning.Note(header, Version())
}
