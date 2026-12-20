package transport

import (
	"net/http"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// signedGetMessage is the refusal of a signed ConnectRPC GET.
const signedGetMessage = "signed calls are sent as POST: remove connect.WithHTTPGet() from authenticated clients"

// signedGetRefusal refuses, before sending, a ConnectRPC GET signed with an
// API key. A signed call is signed as the POST the SDK sends: its signature
// covers the procedure URL and the message body. connect.WithHTTPGet() sends
// a side-effect-free call as a GET instead, with the message in the URL's
// query and no body, which that signature can't verify, so the API would
// refuse it as an invalid signature. A ConnectRPC GET carries the connect=v1
// query parameter; an unsigned one, and every other request, is sent as is.
type signedGetRefusal struct {
	base http.RoundTripper
}

func (r signedGetRefusal) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && req.URL.Query().Get("connect") == "v1" && auth.IsSigned(req.Header) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &sdkerrors.ValidationError{Msg: signedGetMessage, Code: "ERROR_CODE_INVALID_REQUEST"}
	}
	base := r.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}
