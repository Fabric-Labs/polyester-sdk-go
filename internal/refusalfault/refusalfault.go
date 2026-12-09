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
)

var newRefusal func(msg string, fault error) error

// New is the refusal msg, an *errors.ValidationError with no code, of the
// mistake fault.
func New(msg string, fault error) error {
	return newRefusal(msg, fault)
}

// Install sets the constructor New uses. Package errors installs it when it
// is initialized; nothing else calls it.
func Install(constructor func(msg string, fault error) error) {
	newRefusal = constructor
}
