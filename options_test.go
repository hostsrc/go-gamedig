package gamedig

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hostsrc/go-gamedig/internal/fixture"
)

// replyBytes is the total size of a fixture's replies.
func replyBytes(f *fixture.Fixture) int {
	n := 0
	for _, e := range f.Exchanges {
		for _, r := range e.Responses {
			n += len(r)
		}
	}
	return n
}

// queryFixture replays a fixture with opts adjusted by edit and returns the
// normalized result as decoded JSON, and the client addresses the fixture
// server saw (fixture.Server.Sources).
func queryFixture(t *testing.T, f *fixture.Fixture, edit func(*Options)) (v any, sources []string, err error) {
	t.Helper()
	srv, err := fixture.Serve(f.Exchanges)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		srv.Close()
		sources = srv.Sources()
	}()
	opts := fixtureOptions(t, f, srv.Port())
	edit(&opts)
	res, err := Query(context.Background(), opts)
	if err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(fixture.Normalize(m, srv.Port()))
	_ = json.Unmarshal(b, &v)
	return v, nil, nil
}

var takenPorts sync.Map

// freePort returns a loopback port that was free for both UDP and TCP a
// moment ago and that no other test of this process got. It is picked
// below the kernels' ephemeral ranges (Linux 32768+, macOS 49152+), so a
// socket opened meanwhile without a port can't be given it.
func freePort(t *testing.T) int {
	t.Helper()
	start := 20000 + rand.IntN(10000)
	for i := range 1000 {
		port := 20000 + (start-20000+i)%10000
		if _, taken := takenPorts.LoadOrStore(port, true); taken {
			continue
		}
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		u.Close()
		if err != nil {
			continue
		}
		l.Close()
		return port
	}
	t.Fatal("no free port")
	return 0
}

// bindDial is a Dial that sends from 127.0.0.1:port, UDP and TCP alike,
// and records the networks and addresses dialed.
func bindDial(t *testing.T, port int, mu *sync.Mutex, dialed map[string]string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		dialed[network] = address
		mu.Unlock()
		d := net.Dialer{LocalAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}}
		if network == "tcp" {
			d.LocalAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
		}
		c, err := d.DialContext(ctx, network, address)
		if err != nil {
			t.Logf("dial %s %s from port %d: %v", network, address, port, err)
		}
		return c, err
	}
}

// checkSources fails unless every packet and connection the fixture server
// saw came from port, and each network the fixture uses was seen.
func checkSources(t *testing.T, f *fixture.Fixture, sources []string, port int) {
	t.Helper()
	seen := map[string]bool{}
	for _, s := range sources {
		network, addr, _ := strings.Cut(s, " ")
		seen[network] = true
		if _, p, _ := net.SplitHostPort(addr); p != strconv.Itoa(port) {
			t.Errorf("server saw %s, want only source port %d", s, port)
		}
	}
	for _, e := range f.Exchanges {
		network := "udp"
		if e.IsTCP() {
			network = "tcp"
		}
		if !seen[network] {
			t.Errorf("server saw no %s from the client (sources %v)", network, sources)
		}
	}
}

// One fixture per protocol family. Every connection must go through
// Options.Dial, the output must not change, and a cap of exactly the bytes
// the fixture server sends must not trip.
func TestDialHookAndCapPerProtocol(t *testing.T) {
	for _, tt := range []struct {
		file     string
		networks []string
	}{
		{"info_challenge.json", []string{"udp"}}, // valve
		{"goldsrc_split.json", []string{"udp"}},  // goldsrc
		{"minecraft_all_three.json", []string{"tcp", "udp"}},
		{"minecraft_bedrock_only.json", []string{"tcp", "udp"}},
		{"quake2_status.json", []string{"udp"}},
		{"quake3_cod4.json", []string{"udp"}},
		{"gamespy1_bf1942.json", []string{"udp"}},
		{"gamespy2_basic.json", []string{"udp"}},
		{"gamespy3_no_challenge.json", []string{"udp"}},
		{"ase_mta.json", []string{"udp"}},
		{"unreal2_ut2004.json", []string{"udp"}},
	} {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			f, err := fixture.Load(filepath.Join("testdata", tt.file))
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal(f.Expected, &want); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			dialed := map[string]string{}
			port := freePort(t)
			got, sources, err := queryFixture(t, f, func(o *Options) { o.Dial = bindDial(t, port, &mu, dialed) })
			if err != nil {
				t.Fatalf("with Dial: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("with Dial, output differs\n got: %v\nwant: %s", got, f.Expected)
			}
			mu.Lock()
			for _, n := range tt.networks {
				if !strings.HasPrefix(dialed[n], "127.0.0.1:") {
					t.Errorf("%s connection did not go through Dial (dialed %v)", n, dialed)
				}
			}
			mu.Unlock()
			// Nothing reached the server except through Dial.
			checkSources(t, f, sources, port)

			got, _, err = queryFixture(t, f, func(o *Options) { o.MaxResponseBytes = replyBytes(f) })
			if err != nil {
				t.Fatalf("with MaxResponseBytes=%d: %v", replyBytes(f), err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("with MaxResponseBytes, output differs\n got: %v\nwant: %s", got, f.Expected)
			}

			_, _, err = queryFixture(t, f, func(o *Options) { o.MaxResponseBytes = 8 })
			if !errors.Is(err, ErrResponseTooLarge) {
				t.Errorf("with MaxResponseBytes=8: err = %v, want ErrResponseTooLarge", err)
			}
		})
	}
}

// With Dial set, a Minecraft host name goes to Dial as it is: no SRV or
// DNS lookup (".invalid" never resolves, so any lookup would fail the
// query), and every packet leaves from the port Dial binds.
func TestDialMinecraftHostNameNotResolved(t *testing.T) {
	f, err := fixture.Load(filepath.Join("testdata", "minecraft_bedrock_only.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := fixture.Serve(f.Exchanges)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	opts := fixtureOptions(t, f, srv.Port())
	opts.Host = "mc.gamedig.invalid"
	port := freePort(t)
	var mu sync.Mutex
	dialed := map[string]string{}
	bind := bindDial(t, port, &mu, dialed)
	opts.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, p, _ := net.SplitHostPort(address)
		if host != opts.Host {
			t.Errorf("dial %s %s, want the name as given", network, address)
		}
		return bind(ctx, network, net.JoinHostPort("127.0.0.1", p))
	}
	res, err := Query(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Name == "" {
		t.Errorf("res = %+v", res)
	}
	srv.Close()
	checkSources(t, f, srv.Sources(), port)
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 2 {
		t.Errorf("dialed %v, want tcp and udp", dialed)
	}
}

// udpFlood answers every datagram with burst datagrams of size bytes and
// records the source address of what it receives.
type udpFlood struct {
	conn     *net.UDPConn
	received atomic.Int64
	mu       sync.Mutex
	from     []*net.UDPAddr
}

func newUDPFlood(t *testing.T, size, burst int) *udpFlood {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s := &udpFlood{conn: conn}
	t.Cleanup(func() { conn.Close() })
	junk := bytes.Repeat([]byte{'x'}, size)
	go func() {
		buf := make([]byte, 2048)
		for {
			_, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			s.received.Add(1)
			s.mu.Lock()
			s.from = append(s.from, from)
			s.mu.Unlock()
			for range burst {
				_, _ = conn.WriteToUDP(junk, from)
			}
		}
	}()
	return s
}

func (s *udpFlood) port() int { return s.conn.LocalAddr().(*net.UDPAddr).Port }

// A server that answers every request with far more than the cap stops
// the query with ErrResponseTooLarge, and the attempts left are not made.
// The dial hook binds the source port, which the server sees.
func TestMaxResponseBytesStopsFloodingServer(t *testing.T) {
	srv := newUDPFlood(t, 1400, 50)
	src := freePort(t)
	var dials atomic.Int64
	_, err := Query(context.Background(), Options{
		Type: "protocol-valve", Host: "127.0.0.1", Port: srv.port(), GivenPortOnly: true,
		MaxRetries: 5, SocketTimeout: 500 * time.Millisecond, AttemptTimeout: 2 * time.Second,
		MaxResponseBytes: 4096,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dials.Add(1)
			d := net.Dialer{LocalAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: src}}
			return d.DialContext(ctx, network, address)
		},
	})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
	var ae *AttemptsError
	if !errors.As(err, &ae) || len(ae.Errors) >= 5 {
		t.Errorf("err = %v, want an *AttemptsError that stopped early", err)
	}
	if n := dials.Load(); n != int64(len(ae.Errors)) {
		t.Errorf("%d dials for %d attempts", n, len(ae.Errors))
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, from := range srv.from {
		if from.Port != src {
			t.Errorf("request from port %d, want the bound port %d", from.Port, src)
		}
	}
}

// The cap holds across attempts: each attempt reads one 1000-byte junk
// reply, so the third crosses 2500 bytes and ends the query.
func TestMaxResponseBytesAcrossAttempts(t *testing.T) {
	srv := newUDPFlood(t, 1000, 1)
	_, err := Query(context.Background(), Options{
		Type: "protocol-valve", Host: "127.0.0.1", Port: srv.port(), GivenPortOnly: true,
		MaxRetries: 10, SocketTimeout: 200 * time.Millisecond, MaxResponseBytes: 2500,
	})
	var ae *AttemptsError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *AttemptsError", err)
	}
	if len(ae.Errors) != 3 || !errors.Is(ae.Errors[2], ErrResponseTooLarge) || errors.Is(ae.Errors[1], ErrResponseTooLarge) {
		t.Errorf("attempts: %v", ae.Errors)
	}
}

// A Minecraft server declaring a 1 MiB status packet and streaming it is
// cut off at the cap on the TCP connection, though it shares the budget
// with the UDP sub-queries.
func TestMaxResponseBytesMinecraftTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var sent atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				hdr := binary.AppendUvarint(nil, 1<<20)
				_, _ = c.Write(hdr)
				chunk := bytes.Repeat([]byte{'a'}, 16<<10)
				for range 64 {
					n, err := c.Write(chunk)
					sent.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	_, err = Query(context.Background(), Options{
		Type: "minecraft", Host: "127.0.0.1", Port: port, GivenPortOnly: true,
		SocketTimeout: 2 * time.Second, MaxResponseBytes: 64 << 10,
	})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
}

func TestDialHookErrorsAndNilConn(t *testing.T) {
	boom := errors.New("boom")
	for _, typ := range []string{"protocol-valve", "protocol-quake3", "minecraft"} {
		_, err := Query(context.Background(), Options{
			Type: typ, Host: "127.0.0.1", Port: 1, GivenPortOnly: true, SocketTimeout: 100 * time.Millisecond,
			Dial: func(context.Context, string, string) (net.Conn, error) { return nil, boom },
		})
		// Minecraft reports only that no sub-query succeeded.
		if err == nil || typ != "minecraft" && !errors.Is(err, boom) {
			t.Errorf("%s: err = %v, want the Dial error", typ, err)
		}
		_, err = Query(context.Background(), Options{
			Type: typ, Host: "127.0.0.1", Port: 1, GivenPortOnly: true, SocketTimeout: 100 * time.Millisecond,
			Dial: func(context.Context, string, string) (net.Conn, error) { return nil, nil },
		})
		if err == nil || typ != "minecraft" && !strings.Contains(err.Error(), "returned no connection") {
			t.Errorf("%s: nil conn: err = %v", typ, err)
		}
	}
}
