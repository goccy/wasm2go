// Package defect turns a panic of the translator into an error.
package defect

import (
	"fmt"
	"runtime/debug"
)

// Recover, deferred, makes a panic an error, with the stack for a report. A
// panic of the translator is a defect of it, whatever the module, but a program
// that uses the translator as a library has to go on.
func Recover(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("defect of the translator: %v\n%s", r, debug.Stack())
	}
}
