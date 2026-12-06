package guard

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRecover(t *testing.T) {
	err := func() (err error) {
		defer Recover(&err)
		panic("boom")
	}()
	var pe *PanicError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPanic) || pe.Value != "boom" || len(pe.Stack) == 0 {
		t.Fatalf("err = %#v", err)
	}
	if err.Error() != "recovered panic: boom" {
		t.Errorf("message %q", err.Error())
	}
	// Marshalling an error by accident must not leak the stack.
	if b, err := json.Marshal(pe); err != nil || string(b) != "{}" {
		t.Errorf("json = %s, %v; want {}", b, err)
	}
}
