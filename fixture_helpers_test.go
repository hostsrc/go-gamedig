package gamedig

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hostsrc/go-gamedig/internal/fixture"
)

// fixtureOptions maps the node-gamedig flags fixtures use to Options.
func fixtureOptions(t *testing.T, f *fixture.Fixture, port int) Options {
	t.Helper()
	opts := Options{Host: "127.0.0.1", Port: port, GivenPortOnly: true}
	for _, a := range f.Args {
		k, v, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		switch k {
		case "type":
			opts.Type = v
		case "socketTimeout":
			ms, _ := strconv.Atoi(v)
			opts.SocketTimeout = time.Duration(ms) * time.Millisecond
		case "requestRules":
			opts.RequestRules = true
		case "requestPlayers":
			opts.SkipPlayers = v == "false"
		case "stripColors":
			opts.KeepColors = v == "false"
		default:
			t.Fatalf("flag %q not mapped", a)
		}
	}
	return opts
}
