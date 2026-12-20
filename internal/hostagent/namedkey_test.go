package hostagent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocksolidlabs/conductor/internal/proto"
	"github.com/rocksolidlabs/conductor/internal/session"
	"github.com/rocksolidlabs/conductor/internal/session/sessiontest"
)

// A key message (proto.Key) from a viewer goes on its keys queue with its
// keystrokes: written in the order sent, while the frames after it go on
// being handled; one past its bounds is refused, nothing queued.
func TestAViewersNamedKeyIsWrittenInItsTurn(t *testing.T) {
	v := newSubmitViewer(t, 10*time.Millisecond)
	v.hold()
	v.key("a")
	v.send(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape})
	v.key("b")
	for _, m := range v.sync() {
		if m["t"] == proto.CtlError {
			t.Fatalf("error %v", m)
		}
	}
	want := []string{"a", "\x1b", "b"}
	if typed := v.typed(v.release(), len(want)); fmt.Sprint(typed) != fmt.Sprint(want) {
		t.Fatalf("typed %q, want %q", typed, want)
	}
	v.send(proto.Key{T: proto.CtlKey, Key: "tab"})
	bad := false
	for _, m := range v.sync() {
		bad = bad || m["t"] == proto.CtlError && m["code"] == proto.ErrCodeBadFrame
	}
	if !bad {
		t.Fatal("a key past its bounds was not refused")
	}
}

// A view-only viewer's key message is refused on the frame loop and never
// queued.
func TestAViewOnlyViewersNamedKeyIsRefused(t *testing.T) {
	proc := sessiontest.NewFakeProc()
	local := session.NewLocal(session.Info{ID: "s", Cwd: t.TempDir(), Cols: 80, Rows: 24}, proc, session.Options{Log: discardLog})
	t.Cleanup(func() { proc.End(0) })
	a := &agent{opts: Options{}, local: local, peers: map[string]*peer{}, log: discardLog}
	p := newPeer(a, "0123456789abcdef", session.RoleView, "", "", false)
	frames := make(chan []byte, 64)
	sub, err := local.AttachWith(session.AttachOptions{ID: p.id, Role: session.RoleView, Name: "guest"}, sinkFunc(func(f []byte) { frames <- f }))
	if err != nil {
		t.Fatal(err)
	}
	p.sub = sub
	t.Cleanup(p.close)
	p.handleFrame(proto.Frame{Type: proto.TypeControl, Payload: proto.MustControl(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape})[1:]})
	untilControl(t, frames, func(m map[string]any) bool { return m["t"] == proto.CtlError && m["code"] == proto.ErrCodeReadOnly })
	p.keys.mu.Lock()
	running := p.keys.running
	p.keys.mu.Unlock()
	if running {
		t.Fatal("a view-only viewer's key was queued")
	}
	select {
	case b := <-proc.Input:
		t.Fatalf("written %q", b)
	case <-time.After(100 * time.Millisecond):
	}
}

// keyPeer is a peer of role on local, attached, its frames sent to the
// returned channel.
func keyPeer(t *testing.T, local *session.Local, role session.Role) (*peer, <-chan []byte) {
	t.Helper()
	a := &agent{opts: Options{}, local: local, peers: map[string]*peer{}, log: discardLog}
	p := newPeer(a, "0123456789abcdef", role, "", "", false)
	frames := make(chan []byte, 256)
	sub, err := local.AttachWith(session.AttachOptions{ID: p.id, Role: role, Name: "guest", NamedKeys: true}, sinkFunc(func(f []byte) {
		select {
		case frames <- f:
		default:
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	p.sub = sub
	t.Cleanup(p.close)
	return p, frames
}

// sendKey hands p a key message naming Escape, as its data channel does.
func sendKey(p *peer) {
	p.handleFrame(proto.Frame{Type: proto.TypeControl, Payload: proto.MustControl(proto.Key{T: proto.CtlKey, Key: proto.KeyEscape})[1:]})
}

// writeCounted is a fake process that counts every write the session asks
// of it, landed or refused (a stopped process refuses one).
type writeCounted struct {
	*sessiontest.FakeProc
	writes atomic.Int64
}

func (w *writeCounted) Write(b []byte) (int, error) {
	w.writes.Add(1)
	return w.FakeProc.Write(b)
}

// A viewer's key message to a session in its chat is refused as its bytes
// would be, nothing sent to the agent: not_terminal for a controller, and
// read_only for a view-only viewer, whose role is looked at first. A
// host's own session never moves (TestAHostsChatIsNeverEndedByAMove); the
// server's switchyard uplink's viewer of a server session does. A
// controller's key during that move, held through the move's own seam
// (AfterOldExit), is answered input_failed in this package's words,
// never moving, and no write of it is asked of the terminal the move
// stopped (counted at the process, which would refuse it in the same
// words), nor is the session's written fact set; the chat the move then
// starts, once it has settled, was sent nothing and no terminal was
// started. The answer alone cannot tell the move's refusal from a write
// the stopped process refused, whose words here are the same: the count
// of writes asked and the written fact do (with input()'s move check
// removed, the key is a write asked of the stopped terminal, and
// written). The server's own test (internal/api,
// TestAKeyMessageInAMoveOrAChatWritesNothing) holds the move's own words.
func TestAViewersNamedKeyInAChatOrAMoveWritesNothing(t *testing.T) {
	errorOf := func(m map[string]any) bool { return m["t"] == proto.CtlError }
	t.Run("in a chat", func(t *testing.T) {
		for _, c := range []struct {
			role session.Role
			code string
		}{{session.RoleControl, proto.ErrCodeNotTerminal}, {session.RoleView, proto.ErrCodeReadOnly}} {
			proc := sessiontest.NewFakeProc()
			local := session.NewLocal(session.Info{ID: "s", Cwd: t.TempDir(), Cols: 80, Rows: 24}, proc, session.Options{Log: discardLog})
			t.Cleanup(func() { proc.End(0) })
			f := sessiontest.NewFakeProtocol()
			f.ProtocolName = "claude-stream-json"
			if err := sessiontest.EnterProtocol(local, f.Start()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = local.Stop(context.Background()) })
			p, frames := keyPeer(t, local, c.role)
			sendKey(p)
			if m := untilControl(t, frames, errorOf); m["code"] != c.code {
				t.Fatalf("%s: a key in the chat: %v", c.role, m)
			}
			if sent := f.Sent(); len(sent) != 0 {
				t.Fatalf("%s: the agent was sent %+v", c.role, sent)
			}
		}
	})
	t.Run("during a move of the server's session", func(t *testing.T) {
		fake := sessiontest.NewFakeProc()
		proc := &writeCounted{FakeProc: fake}
		local := session.NewLocal(session.Info{ID: "s", Kind: session.KindServer, Cwd: t.TempDir(), Cols: 80, Rows: 24,
			AgentSession: &session.AgentSession{ID: "conv-uplink-key", Resumable: true}}, proc, session.Options{Log: discardLog, FreshChat: true})
		reached, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		let := func() { once.Do(func() { close(release) }) }
		var mu sync.Mutex
		var started []*sessiontest.FakeProc
		t.Cleanup(func() {
			let()
			_ = local.Stop(context.Background())
			fake.End(0)
			mu.Lock()
			defer mu.Unlock()
			for _, np := range started {
				np.End(0)
			}
		})
		p, frames := keyPeer(t, local, session.RoleControl)
		f := sessiontest.NewFakeProtocol()
		f.ProtocolName = "claude-stream-json"
		terminal := func(context.Context, string, uint16, uint16) (session.Process, error) {
			np := sessiontest.NewFakeProc()
			mu.Lock()
			started = append(started, np)
			mu.Unlock()
			return np, nil
		}
		local.SetAttention(session.AttentionDone, "a turn of its own", session.SourceAPI)
		hold := func() {
			close(reached)
			<-release
		}
		if st, err := local.SwapWay(session.WayProtocol, session.MoveStarts{Protocol: f.Start(), Terminal: terminal, Gone: session.GroupGone, AfterOldExit: hold}); err != nil || !st.Moving {
			t.Fatalf("the move: %+v %v", st, err)
		}
		select {
		case <-reached:
		case <-time.After(30 * time.Second):
			t.Fatal("the move never reached its hold")
		}
		sendKey(p)
		if m := untilControl(t, frames, errorOf); m["code"] != "input_failed" || m["message"] != "input could not be delivered" {
			t.Fatalf("a key during the move: %v", m)
		}
		if n := proc.writes.Load(); n != 0 || local.Written() {
			t.Fatalf("during the move: writes asked of the stopped terminal %d, written %v", n, local.Written())
		}
		let()
		deadline := time.Now().Add(30 * time.Second)
		for local.Moving() || local.Way() != session.WayProtocol {
			if time.Now().After(deadline) {
				t.Fatalf("the move never settled in its chat: way %s, moving %v", local.Way(), local.Moving())
			}
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		n := len(started)
		mu.Unlock()
		select {
		case b := <-fake.Input:
			t.Fatalf("the terminal's program read %q", b)
		default:
		}
		if sent := f.Sent(); len(sent) != 0 || n != 0 || proc.writes.Load() != 0 {
			t.Fatalf("the chat was sent %+v, terminals started %d, writes %d", sent, n, proc.writes.Load())
		}
	})
}
