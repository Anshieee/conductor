package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A key message (proto.Key) on the server's own viewer socket: told by the
// welcome of a session that opens in Chat, and of one in its terminal whose
// launch could start a fresh chat (issue 1282), written as INPUT is, in the
// read loop, so in its turn among the connection's keys; refused, the
// connection kept, past its bounds; read_only from a view link; on a
// session in its terminal that does not open in Chat, its bytes as INPUT's.

// programReads reads the next write the program p took, within a bound.
func programReads(t *testing.T, p *sessiontest.FakeProc) string {
	t.Helper()
	select {
	case b := <-p.Input:
		return string(b)
	case <-time.After(10 * time.Second):
		t.Fatal("the program read nothing")
		return ""
	}
}

// welcomeOf reads c's welcome after its hello.
func welcomeOf(t *testing.T, c *wsClient) map[string]any {
	t.Helper()
	c.hello(80, 24)
	return c.expectControl(proto.CtlWelcome)
}

func TestAKeyMessageIsWrittenInItsTurn(t *testing.T) {
	for _, opens := range []bool{true, false} {
		name := "a session that opens in Chat"
		if !opens {
			name = "a session in its terminal"
		}
		t.Run(name, func(t *testing.T) {
			c := newMoveEnv(t, nil, nil)
			terms := openingTerminals(c)
			body := map[string]any{}
			if opens {
				body["way"] = session.WayProtocol
			}
			code, out := c.launchAs(t, body)
			if code != http.StatusCreated {
				t.Fatalf("the launch: %d %v", code, out)
			}
			id := out["id"].(string)
			ws := dialViewer(t, c.testEnv, id, adminToken)
			// The terminal's launch could start a fresh chat: its page
			// names an Escape too.
			if w := welcomeOf(t, ws); w["escapeKey"] != true || (!opens && w["fresh"] != true) {
				t.Fatalf("the welcome: %v", w)
			}
			ws.expectControl(proto.CtlReady)
			p := terms()[0]
			key := proto.MustControl(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape})
			ws.send(proto.Encode(proto.TypeInput, []byte("a")))
			ws.send(key)
			ws.send(proto.Encode(proto.TypeInput, []byte("b")))
			for _, want := range []string{"a", "\x1b", "b"} {
				if got := programReads(t, p); got != want {
					t.Fatalf("the program read %q, want %q", got, want)
				}
			}
			// Past its bounds: refused in words, nothing written, the
			// connection kept.
			ws.send(proto.Encode(proto.TypeControl, []byte(`{"t":"key","key":"tab"}`)))
			if e := ws.expectControl(proto.CtlError); e["code"] != proto.ErrCodeBadFrame {
				t.Fatalf("a key past its bounds: %v", e)
			}
			ws.send(proto.Encode(proto.TypeInput, []byte("c")))
			if got := programReads(t, p); got != "c" {
				t.Fatalf("after the refusal the program read %q", got)
			}
		})
	}
}

func TestAKeyMessageFromAViewLinkIsReadOnly(t *testing.T) {
	c := newMoveEnv(t, nil, nil)
	terms := openingTerminals(c)
	code, out := c.launchAs(t, map[string]any{"way": session.WayProtocol})
	if code != http.StatusCreated {
		t.Fatalf("the launch: %d %v", code, out)
	}
	id := out["id"].(string)
	_, lo := c.do("POST", "/api/sessions/"+id+"/links", adminToken, map[string]any{"role": "view"})
	ws := dialViewer(t, c.testEnv, id, lo["token"].(string))
	welcomeOf(t, ws)
	ws.send(proto.MustControl(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape}))
	if e := ws.expectControl(proto.CtlError); e["code"] != proto.ErrCodeReadOnly {
		b, _ := json.Marshal(e)
		t.Fatalf("a view link's key: %s", b)
	}
	select {
	case b := <-terms()[0].Input:
		t.Fatalf("the program read %q", b)
	default:
	}
}

// A key message on the server's own socket to a session during a move, and
// in its chat, is refused as INPUT's bytes would be, nothing written, the
// connection kept (docs/protocol.md, the key row): during a move
// input_failed in the move's words, held through the move's own seam
// (AfterOldExit) so that the key lands while it runs; in the chat
// not_terminal. A view link's key is told the same: the socket looks at the
// move and the way before the role.
func TestAKeyMessageInAMoveOrAChatWritesNothing(t *testing.T) {
	e := newTestEnv(t, nil)
	p := sessiontest.NewFakeProc()
	l := session.NewLocal(session.Info{ID: session.NewID(), Name: "named key", Kind: session.KindServer, Cwd: t.TempDir(), Status: session.StatusRunning, Cols: 80, Rows: 24,
		AgentSession: &session.AgentSession{ID: "conv-named-key", Resumable: true}}, p, session.Options{ScrollbackBytes: 4096, Transport: proto.TransportWS, FreshChat: true})
	if err := e.srv.registry.Add(l); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() {
		let()
		_ = l.Stop(context.Background())
		e.srv.registry.Remove(l.Info().ID)
		p.End(0)
	})
	id := l.Info().ID
	ws := dialViewer(t, e, id, adminToken)
	if w := welcomeOf(t, ws); w["escapeKey"] != true {
		t.Fatalf("the welcome: %v", w)
	}
	ws.expectControl(proto.CtlReady)
	_, lo := e.do("POST", "/api/sessions/"+id+"/links", adminToken, map[string]any{"role": "view"})
	vw := dialViewer(t, e, id, lo["token"].(string))
	welcomeOf(t, vw)
	vw.expectControl(proto.CtlReady)
	f := sessiontest.NewFakeProtocol()
	f.ProtocolName = "claude-stream-json"
	var mu sync.Mutex
	var started []*sessiontest.FakeProc
	terminal := func(context.Context, string, uint16, uint16) (session.Process, error) {
		np := sessiontest.NewFakeProc()
		mu.Lock()
		started = append(started, np)
		mu.Unlock()
		return np, nil
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, np := range started {
			np.End(0)
		}
	})
	// A move after a turn of its own, as a person's press makes it, held
	// once the terminal's process has exited and before the chat starts.
	l.SetAttention(session.AttentionDone, "a turn of its own", session.SourceAPI)
	hold := func() {
		close(reached)
		<-release
	}
	if st, err := l.SwapWay(session.WayProtocol, session.MoveStarts{Protocol: f.Start(), Terminal: terminal, Gone: session.GroupGone, AfterOldExit: hold}); err != nil || !st.Moving {
		t.Fatalf("the move: %+v %v", st, err)
	}
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the move never reached its hold")
	}
	key := proto.MustControl(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape})
	ws.send(key)
	if m := ws.expectControl(proto.CtlError); m["code"] != "input_failed" || m["message"] != session.MovingWords {
		t.Fatalf("a key during the move: %v", m)
	}
	vw.send(key)
	if m := vw.expectControl(proto.CtlError); m["code"] != "input_failed" || m["message"] != session.MovingWords {
		t.Fatalf("a view link's key during the move: %v", m)
	}
	let()
	until(t, "the chat", func() bool { return !l.Moving() && l.Way() == session.WayProtocol })
	ws.send(key)
	if m := ws.expectControl(proto.CtlError); m["code"] != proto.ErrCodeNotTerminal || m["message"] != session.NotTerminalWords {
		t.Fatalf("a key in the chat: %v", m)
	}
	vw.send(key)
	if m := vw.expectControl(proto.CtlError); m["code"] != proto.ErrCodeNotTerminal || m["message"] != session.NotTerminalWords {
		t.Fatalf("a view link's key in the chat: %v", m)
	}
	select {
	case b := <-p.Input:
		t.Fatalf("the terminal's program read %q", b)
	default:
	}
	mu.Lock()
	n := len(started)
	mu.Unlock()
	if sent := f.Sent(); len(sent) != 0 || n != 0 {
		t.Fatalf("the chat was sent %+v, terminals started %d", sent, n)
	}
}
