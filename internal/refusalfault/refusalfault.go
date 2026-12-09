// Package refusalfault names the mistake behind a refusal the SDK makes
// before sending. Such a refusal is still an *errors.ValidationError, and
// errors.Is(err, fault) tells which mistake it refuses, so the code that
// gives it the contract's code reads the mistake, never the message.
package refusalfault

import "errors"

// The mistakes a refusal made before sending can name.
var (
	// ErrZeroID is a public ID that decodes to 0, which names nothing.
	ErrZeroID = errors.New("the public ID decodes to 0")
	// ErrNotPositive is a price or quantity that is not greater than 0.
	ErrNotPositive = errors.New("the value is not greater than 0")
	// ErrTooPrecise is a decimal with more decimal places than its scale.
	ErrTooPrecise = errors.New("the decimal has more decimal places than its scale")
	// ErrMalformedID is an ID string that is no public ID: not its canonical
	// base58 spelling, or beyond uint64.
	ErrMalformedID = errors.New("the ID is not a public ID")
	// ErrHandlerCheck is a mistake the request's schema allows, which the
	// API refuses in its handler, after the request's schema. On an orders
	// or triggers write it comes after the sub-account too.
	ErrHandlerCheck = errors.New("the API refuses it in its handler, after the schema")
	// ErrItemShape is a batch replace item's mistake the API's handler
	// refuses for the whole request while checking each item's shape, before
	// it checks any item's values against the pair's grid.
	ErrItemShape = errors.New("the API refuses the whole batch for the item's shape, before any item's grid")
)

var (
	newRefusal func(msg string, fault error) error
	markFault  func(err, fault error) error
)

// New is the refusal msg, an *errors.ValidationError with no code, of the
// mistake fault.
func New(msg string, fault error) error {
	return newRefusal(msg, fault)
}

// Mark is err, a refusal made before sending (an *errors.ValidationError),
// that also names the mistake fault; errors.Is reports both its faults. Any
// other err is returned as it is.
func Mark(err, fault error) error {
	return markFault(err, fault)
}

// Install sets the functions New and Mark use. Package errors installs them
// when it is initialized; nothing else calls it.
func Install(constructor func(msg string, fault error) error, mark func(err, fault error) error) {
	newRefusal, markFault = constructor, mark
}
