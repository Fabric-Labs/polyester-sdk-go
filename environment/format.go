package environment

import (
	"fmt"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
)

// An endpoint URL can carry a credential: a hosted RPC provider's key in its
// path, a query key, userinfo. A printed environment shows each endpoint URL
// with its scheme, host and port only, for every fmt verb. The values
// themselves, and their JSON encoding, are kept as given.

// plainAccountAbstraction and plainEnvironment have the fields of their
// environment types without their methods, so fmt prints them field by field.
type plainAccountAbstraction AccountAbstractionEnvironment

type plainEnvironment PolyesterEnvironment

func (aa AccountAbstractionEnvironment) printable() plainAccountAbstraction {
	aa.BundlerURL = redact.URL(aa.BundlerURL)
	aa.PaymasterURL = redact.URL(aa.PaymasterURL)
	return plainAccountAbstraction(aa)
}

// String prints aa with its bundler and paymaster URLs reduced to their
// scheme, host and port.
func (aa AccountAbstractionEnvironment) String() string { return fmt.Sprintf("%+v", aa.printable()) }

// GoString prints aa for %#v as String does.
func (aa AccountAbstractionEnvironment) GoString() string {
	return "environment.AccountAbstractionEnvironment" +
		strings.TrimPrefix(fmt.Sprintf("%#v", aa.printable()), "environment.plainAccountAbstraction")
}

// Format prints aa with its URLs reduced, for every verb.
func (aa AccountAbstractionEnvironment) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = fmt.Fprint(f, aa.GoString())
		return
	}
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), aa.printable())
}

func (env PolyesterEnvironment) printable() plainEnvironment {
	env.APIURL = redact.URL(env.APIURL)
	env.WebsocketURL = redact.URL(env.WebsocketURL)
	env.RPCURL = redact.URL(env.RPCURL)
	return plainEnvironment(env)
}

// String prints env with its API, WebSocket, RPC, bundler and paymaster URLs
// reduced to their scheme, host and port.
func (env PolyesterEnvironment) String() string { return fmt.Sprintf("%+v", env.printable()) }

// GoString prints env for %#v as String does.
func (env PolyesterEnvironment) GoString() string {
	return "environment.PolyesterEnvironment" +
		strings.TrimPrefix(fmt.Sprintf("%#v", env.printable()), "environment.plainEnvironment")
}

// Format prints env with its URLs reduced, for every verb.
func (env PolyesterEnvironment) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = fmt.Fprint(f, env.GoString())
		return
	}
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), env.printable())
}
