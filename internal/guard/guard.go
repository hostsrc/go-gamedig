// Package guard turns panics in code that handles server replies into
// errors. Servers are untrusted: a reply that trips a bug in a parser must
// fail that query, not crash the program. A panic in a goroutine cannot be
// recovered by whoever started it, so every goroutine that touches network
// data defers Recover itself.
package guard

import (
	"errors"
	"fmt"
	"runtime/debug"
)

// ErrPanic is matched (with errors.Is) by every *PanicError.
var ErrPanic = errors.New("recovered panic")

// PanicError is a panic recovered while handling a server's reply. Its
// fields stay out of JSON: the stack is for logs, not for whoever asked
// for the query.
type PanicError struct {
	// Value is what was passed to panic.
	Value any `json:"-"`
	// Stack is the panicking goroutine's stack trace.
	Stack []byte `json:"-"`
}

func (e *PanicError) Error() string { return fmt.Sprintf("%v: %v", ErrPanic, e.Value) }

// Is reports whether target is ErrPanic.
func (e *PanicError) Is(target error) bool { return target == ErrPanic }

// Recover, deferred directly, stops a panic and stores it in *errp as a
// *PanicError:
//
//	defer guard.Recover(&err)
func Recover(errp *error) {
	if r := recover(); r != nil {
		*errp = &PanicError{Value: r, Stack: debug.Stack()}
	}
}
