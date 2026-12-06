package gamedig

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

// replayConn is a connection that returns queued replies once something
// was written, then times out.
type replayConn struct {
	mu      sync.Mutex
	replies [][]byte
	wrote   chan struct{}
	closed  chan struct{}
	once    sync.Once
	wonce   sync.Once
}

func newReplayConn(replies ...[]byte) *replayConn {
	return &replayConn{replies: replies, wrote: make(chan struct{}), closed: make(chan struct{})}
}

func (c *replayConn) Read(b []byte) (int, error) {
	select {
	case <-c.wrote:
	case <-c.closed:
		return 0, net.ErrClosed
	case <-time.After(50 * time.Millisecond):
		return 0, os.ErrDeadlineExceeded
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.replies) == 0 {
		select {
		case <-c.closed:
			return 0, net.ErrClosed
		default:
			return 0, os.ErrDeadlineExceeded
		}
	}
	n := copy(b, c.replies[0])
	c.replies = c.replies[1:]
	return n, nil
}

func (c *replayConn) Write(b []byte) (int, error) {
	c.wonce.Do(func() { close(c.wrote) })
	return len(b), nil
}

func (c *replayConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *replayConn) LocalAddr() net.Addr              { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }
func (c *replayConn) RemoteAddr() net.Addr             { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2} }
func (c *replayConn) SetDeadline(time.Time) error      { return nil }
func (c *replayConn) SetReadDeadline(time.Time) error  { return nil }
func (c *replayConn) SetWriteDeadline(time.Time) error { return nil }

// fuzzTypes are the protocols FuzzQueryReplies drives, one per entry.
var fuzzTypes = []string{
	"protocol-valve", "protocol-goldsrc", "minecraft",
	"protocol-quake1", "protocol-quake2", "protocol-quake3", "protocol-hexen2", "protocol-warsow", "protocol-xonotic",
	"protocol-gamespy1", "protocol-gamespy2", "protocol-gamespy3", "protocol-ase", "protocol-unreal2",
}

// FuzzQueryReplies runs whole queries, parsers and result conversion
// included, against replies served through Options.Dial. A panic is
// recovered by Query, so it shows up as ErrPanic, which fails the test.
func FuzzQueryReplies(f *testing.F) {
	f.Add(uint8(0), []byte("\xff\xff\xff\xffIx\x00m\x00f\x00g\x00\x00\x00\x01\x02\x00dl\x00\x01"), []byte{}, []byte{}, []byte{})
	f.Add(uint8(2), []byte("\x1c\x11\x22\x33\x44\x55\x66\x77\x88\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xff\x00\xfe\xfe\xfe\xfe\xfd\xfd\xfd\xfd\x12\x34\x56\x78\x00\x0aMCPE;a;1;1"),
		[]byte("\x09\x00\x00\x00\x01-5\x00"), []byte{}, []byte("\x40\x00\x3e{\"players\":{\"max\":1,\"online\":0},\"description\":\"x\"}"))
	f.Add(uint8(5), []byte("\xff\xff\xff\xffstatusResponse\n\\sv_hostname\\x\n0 1 \"p\"\n"), []byte{}, []byte{}, []byte{})
	f.Add(uint8(9), []byte(`\hostname\a\player_0\b\queryid\1.1\final\`), []byte{}, []byte{}, []byte{})
	f.Add(uint8(12), []byte("EYE1\x04mta\x0522003\x02x"), []byte{}, []byte{}, []byte{})
	f.Fuzz(func(t *testing.T, proto uint8, a, b, c, tcp []byte) {
		typ := fuzzTypes[int(proto)%len(fuzzTypes)]
		res, err := Query(context.Background(), Options{
			Type: typ, Host: "127.0.0.1", Port: 27015, GivenPortOnly: true,
			SocketTimeout: 50 * time.Millisecond, AttemptTimeout: 2 * time.Second,
			RequestRules: proto&0x80 != 0, KeepColors: proto&0x40 != 0,
			Dial: func(_ context.Context, network, _ string) (net.Conn, error) {
				if network == "tcp" {
					return newReplayConn(tcp), nil
				}
				return newReplayConn(a, b, c), nil
			},
		})
		var pe *PanicError
		if errors.As(err, &pe) {
			t.Fatalf("%s: %v\n%s", typ, pe.Value, pe.Stack)
		}
		if err != nil {
			return
		}
		if _, err := json.Marshal(res); err != nil {
			t.Fatalf("%s: marshal: %v", typ, err)
		}
	})
}
