package gamedig

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hostsrc/go-gamedig/internal/fixture"
)

// A reply that makes reply handling panic must fail the query with
// ErrPanic, wherever the panic happens. No parser is known to panic today
// (go test -fuzz finds nothing), so the panic is raised by the Debugf hook
// when it traces the reply, from the same goroutine a parser would run in.
// Before the fix, the Minecraft cases crashed the whole program: their
// replies are handled in goroutines a caller cannot recover.
func TestQueryRecoversReplyPanics(t *testing.T) {
	for _, tt := range []struct {
		name, file, trace string
	}{
		{"valve, Query's goroutine", "info_challenge.json", "<-- "},
		{"minecraft Java sub-query goroutine", "minecraft_java_plain.json", "<--TCP"},
		{"minecraft UDP reader goroutine", "minecraft_bedrock_only.json", "<--UDP"},
		{"minecraft GameSpy 3 sub-query goroutine", "minecraft_java_query.json", "<-- "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, err := fixture.Load(filepath.Join("testdata", tt.file))
			if err != nil {
				t.Fatal(err)
			}
			srv, err := fixture.Serve(f.Exchanges)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			opts := fixtureOptions(t, f, srv.Port())
			var traced []string
			opts.Debugf = func(format string, args ...any) {
				if strings.HasPrefix(format, "recovered panic") {
					traced = append(traced, format)
					return
				}
				if strings.Contains(format, tt.trace) {
					var s []byte
					_ = s[len(args)+7] // index out of range, as a parser bug would
				}
			}
			res, err := Query(context.Background(), opts)
			if res != nil || !errors.Is(err, ErrPanic) {
				t.Fatalf("res = %v, err = %v; want ErrPanic", res, err)
			}
			var pe *PanicError
			if !errors.As(err, &pe) || len(pe.Stack) == 0 || !strings.Contains(err.Error(), "index out of range") {
				t.Errorf("err = %v, want a *PanicError with the panic and its stack", err)
			}
			var ae *AttemptsError
			if !errors.As(err, &ae) {
				t.Errorf("err = %T, want *AttemptsError like any failed query", err)
			}
			if len(traced) == 0 {
				t.Error("the stack was not passed to Debugf")
			}
		})
	}
}
