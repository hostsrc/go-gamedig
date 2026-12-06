// Package gamedig queries game servers for their name, map, players and
// other state. It is a Go port of GameDig (node-gamedig, with protocol
// details cross-checked against rust-gamedig) and returns the same result
// shape and JSON values as node-gamedig 5, so it can replace it as a library or,
// through cmd/gamedig, as a command.
//
// Valve (A2S), Minecraft, Quake 1/2/3, GameSpy 1/2/3, All-Seeing Eye and
// Unreal Engine 2 are implemented, covering 289 of the catalog's 362 games;
// Lookup and Games report the rest as unsupported.
package gamedig

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hostsrc/go-gamedig/internal/guard"
)

// Options select the server and control the query. The zero value of every
// field except Type and Host is a usable default.
type Options struct {
	// Type is a game ID from the catalog, such as "counterstrike16", or
	// "protocol-<name>" to use a protocol directly.
	Type string
	// Host is the server's hostname or IP address.
	Host string
	// Port is the game port. Zero uses the game's default.
	Port int
	// GivenPortOnly queries Port as is, skipping the game's query port
	// offsets and fixed query port.
	GivenPortOnly bool
	// CheckOldIDs also accepts pre-GameDig 5 game IDs.
	CheckOldIDs bool
	// MaxRetries is how many times each candidate port is tried. Default 1,
	// at most 100.
	MaxRetries int
	// NoBreadthOrder tries every retry of a port before the next port.
	NoBreadthOrder bool
	// SocketTimeout bounds each request/response exchange. Default 2s.
	SocketTimeout time.Duration
	// AttemptTimeout bounds one attempt against one port. Default 10s.
	AttemptTimeout time.Duration
	// SkipPlayers skips the player list request.
	SkipPlayers bool
	// RequestRules also requests server rules (cvars).
	RequestRules bool
	// KeepColors keeps Quake 3 color codes (^1, ^Xrrggbb) in names and
	// cvars, like node-gamedig's stripColors=false.
	KeepColors bool
	// Debugf, when set, receives a trace of the query.
	Debugf func(format string, args ...any)

	// Dial, when set, opens every connection the query makes, UDP and TCP,
	// in place of net.Dialer.DialContext, and the query sends nothing
	// else: Minecraft skips its SRV and DNS lookups. network is "udp" or
	// "tcp" and address is host:port with Options.Host as given, for every
	// protocol, so a name is Dial's to resolve. A caller that filters
	// addresses should resolve and check the name itself and pass the IP
	// as Host: checking a name and passing it on leaves Dial a second,
	// possibly different, lookup. The returned conn must
	// behave like net.Dialer's: connected to address, so Write sends to it
	// and Read returns only what it sends. Use it to bind source addresses
	// or ports, or to wrap the conn. The query closes the conn when it is
	// done.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// MaxResponseBytes caps the bytes read from the server over the whole
	// Query call: every packet and connection of every attempt. When a read
	// takes the total past the cap, the query stops and fails with an error
	// that matches ErrResponseTooLarge. 0 means no cap.
	MaxResponseBytes int
}

// Errors returned before any query is sent. Their messages match
// node-gamedig's.
var (
	ErrNoGame      = errors.New("No game specified")
	ErrUnknownGame = errors.New("Invalid game")
	// ErrUnsupported means the game exists but its protocol is not
	// implemented yet.
	ErrUnsupported = errors.New("protocol not implemented yet")
	ErrNoHost      = errors.New("no host given")
)

// Errors a query can fail with when the server misbehaves. They are
// returned inside an *AttemptsError; check them with errors.Is.
var (
	// ErrResponseTooLarge means the server sent more than
	// Options.MaxResponseBytes.
	ErrResponseTooLarge = errors.New("response exceeds MaxResponseBytes")
	// ErrPanic means a reply made the parser panic. The error is a
	// *PanicError, which holds the stack trace.
	ErrPanic = guard.ErrPanic
)

// PanicError is a panic recovered while handling a server's reply. Query
// never lets one through: it fails the attempt with this error instead.
type PanicError = guard.PanicError

// Number is a numeric value that marshals like JavaScript's JSON.stringify:
// NaN and ±Inf become null and -0 becomes 0. Untrusted servers can send any
// float, and encoding/json refuses NaN and Inf.
type Number float64

// MarshalJSON implements json.Marshaler.
func (n Number) MarshalJSON() ([]byte, error) {
	f := float64(n)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return []byte("null"), nil
	}
	if f == 0 {
		return []byte("0"), nil
	}
	// Same thresholds as JavaScript (and encoding/json): exponent form only
	// below 1e-6 or from 1e21, written as 1e-7 rather than 1e-07.
	format := byte('f')
	if abs := math.Abs(f); abs < 1e-6 || abs >= 1e21 {
		format = 'e'
	}
	b := strconv.AppendFloat(nil, f, format, -1, 64)
	if format == 'e' {
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b = append(b[:n-2], b[n-1])
		}
	}
	return b, nil
}

// Player is one player or bot. For the Valve protocol Raw holds "score"
// (int) and "time" (Number, seconds connected).
type Player struct {
	Name string         `json:"name"`
	Raw  map[string]any `json:"raw"`
}

// Result is a server's state in node-gamedig's result shape. Raw holds
// protocol-specific fields under node-gamedig's key names, using only JSON
// value types: string, bool, int, Number, []string, []any,
// map[string]string and map[string]any.
type Result struct {
	Name       string         `json:"name"`
	Map        string         `json:"map"`
	Password   bool           `json:"password"`
	Raw        map[string]any `json:"raw"`
	Version    string         `json:"version"`
	MaxPlayers int            `json:"maxplayers"`
	NumPlayers int            `json:"numplayers"`
	Players    []Player       `json:"players"`
	Bots       []Player       `json:"bots"`
	QueryPort  int            `json:"queryPort"`
	Connect    string         `json:"connect"`
	// Ping is the shortest round trip in milliseconds.
	Ping int `json:"ping"`

	// nodeJSON replaces top-level JSON values whose node-gamedig type
	// differs from the field's Go type (see result_json.go).
	nodeJSON map[string]any
}

// AttemptsError reports that every attempt failed. Errors holds the
// failure of each attempt in order.
type AttemptsError struct {
	Errors []error
}

// Summary is node-gamedig's message for the failure, which cmd/gamedig
// prints: "Failed all N attempts".
func (e *AttemptsError) Summary() string {
	return fmt.Sprintf("Failed all %d attempts", len(e.Errors))
}

func (e *AttemptsError) Error() string {
	msgs := make([]string, len(e.Errors))
	for i, err := range e.Errors {
		msgs[i] = err.Error()
	}
	return e.Summary() + ": " + strings.Join(msgs, "; ")
}

// Unwrap returns the failure of each attempt.
func (e *AttemptsError) Unwrap() []error { return e.Errors }

// target is one attempt: a server address and the caller's options.
type target struct {
	Host string
	Port int
	Opts Options
	// budget, when not nil, holds Opts.MaxResponseBytes across attempts.
	budget *budget
}

// Address is host:port, with IPv6 hosts bracketed.
func (t target) Address() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

// Dial connects to the target; network is "udp" or "tcp".
func (t target) Dial(ctx context.Context, network string) (net.Conn, error) {
	return t.dial(ctx, network, t.Address())
}

// dial opens a connection through Opts.Dial (default net.Dialer) and holds
// its reads to the response budget. Protocols that resolve the address
// themselves, like Minecraft, call it directly.
func (t target) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if err := t.budget.check(); err != nil {
		return nil, err
	}
	dial := t.Opts.Dial
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	conn, err := dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, fmt.Errorf("Options.Dial returned no connection for %s %s", network, address)
	}
	if t.budget != nil {
		conn = &budgetConn{Conn: conn, budget: t.budget}
	}
	return conn, nil
}

// protocolFunc queries one target. It opens and closes its own
// connections, so a protocol can use UDP, TCP or both.
type protocolFunc func(ctx context.Context, t target) (*Result, error)

var (
	protocols = map[string]protocolFunc{}
	// defaultPorts are used when neither the caller nor the catalog gives a
	// port, as node-gamedig's protocol classes do.
	defaultPorts = map[string]int{}
)

// registerProtocol adds a protocol under node-gamedig's protocol name. Each
// protocol registers itself from an init function in its own file
// (protocol_<name>.go), so adding one doesn't touch this file.
func registerProtocol(name string, defaultPort int, run protocolFunc) {
	protocols[name] = run
	if defaultPort != 0 {
		defaultPorts[name] = defaultPort
	}
}

const maxRetries = 100

// Query queries one server. When every attempt fails the error is an
// *AttemptsError.
func Query(ctx context.Context, opts Options) (*Result, error) {
	game, err := Lookup(opts.Type, opts.CheckOldIDs)
	if err != nil {
		return nil, err
	}
	run, ok := protocols[game.Protocol]
	if !ok {
		return nil, fmt.Errorf("%w: %q (game %q)", ErrUnsupported, game.Protocol, opts.Type)
	}
	if opts.Host == "" {
		return nil, ErrNoHost
	}
	if opts.SocketTimeout <= 0 {
		opts.SocketTimeout = 2 * time.Second
	}
	if opts.AttemptTimeout <= 0 {
		opts.AttemptTimeout = 10 * time.Second
	}
	retries := min(max(opts.MaxRetries, 1), maxRetries)

	ports := attemptPorts(game, opts)
	var order []int
	if opts.NoBreadthOrder {
		for _, p := range ports {
			for range retries {
				order = append(order, p)
			}
		}
	} else {
		for range retries {
			order = append(order, ports...)
		}
	}

	var b *budget
	if opts.MaxResponseBytes > 0 {
		b = &budget{max: int64(opts.MaxResponseBytes)}
	}
	var errs []error
	for i, port := range order {
		if port == 0 {
			port = defaultPorts[game.Protocol]
		}
		res, err := attempt(ctx, run, opts, port, b)
		if err == nil {
			return res, nil
		}
		errs = append(errs, fmt.Errorf("attempt #%d port=%d: %w", i+1, port, err))
		// The budget covers the whole query, so a spent one ends it.
		if ctx.Err() != nil || b.check() != nil {
			break
		}
	}
	return nil, &AttemptsError{Errors: errs}
}

// attemptPorts lists candidate query ports in node-gamedig's order. The
// given port is always tried last, even if an offset of 0 already did.
func attemptPorts(game Game, opts Options) []int {
	offsets := game.QueryPortOffsets
	if len(offsets) == 0 {
		offsets = []int{0}
	}
	var ports []int
	switch {
	case opts.Port != 0:
		if !opts.GivenPortOnly {
			for _, off := range offsets {
				ports = append(ports, opts.Port+off)
			}
			if opts.Port == game.Port && game.QueryPort != 0 {
				ports = append(ports, game.QueryPort)
			}
		}
		ports = append(ports, opts.Port)
	case game.QueryPort != 0:
		ports = append(ports, game.QueryPort)
	case game.Port != 0:
		for _, off := range offsets {
			ports = append(ports, game.Port+off)
		}
	default:
		ports = append(ports, 0)
	}
	return ports
}

func attempt(ctx context.Context, run protocolFunc, opts Options, port int, b *budget) (*Result, error) {
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("Invalid tcp/ip port: %d", port)
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, opts.AttemptTimeout)
	defer cancel()

	res, err := runSafely(ctx, run, target{Host: opts.Host, Port: port, Opts: opts, budget: b})
	// Over budget, the attempt fails even if the protocol got an answer
	// (a Minecraft sub-query can) or reported the read error its own way.
	if berr := b.check(); berr != nil {
		return nil, berr
	}
	if err != nil {
		var pe *PanicError
		if errors.As(err, &pe) && opts.Debugf != nil {
			opts.Debugf("recovered panic: %v\n%s", pe.Value, pe.Stack)
		}
		if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
			return nil, fmt.Errorf("Attempt - Timed out after %s", opts.AttemptTimeout)
		}
		return nil, err
	}
	res.QueryPort = port
	if res.Connect == "" {
		res.Connect = opts.Host + ":" + strconv.Itoa(port)
	}
	// Many servers pad their name to sort first in server browsers.
	res.Name = strings.TrimFunc(res.Name, isJSSpace)
	return res, nil
}

// runSafely runs a protocol, turning a panic while it parses a reply into
// a *PanicError.
func runSafely(ctx context.Context, run protocolFunc, t target) (res *Result, err error) {
	defer guard.Recover(&err)
	return run(ctx, t)
}

// isJSSpace matches the characters JavaScript's String.prototype.trim
// removes.
func isJSSpace(r rune) bool {
	return (unicode.IsSpace(r) && r != '\u0085') || r == '\uFEFF'
}
