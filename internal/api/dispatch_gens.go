package api

import (
	"context"
	"sync"

	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// A token's generation (docs/plans/tracker-linking.md, "Sync", rule 17):
// the server's notes made from GitHub's answers (the lookups' verdicts,
// the issues' not_found waits, the names found another repository's, the
// successes that end a wait, the quiet refresh's admissions and image
// downloads) are each made under the token the request used, and a token
// changed since makes them no evidence. So each host has a generation,
// which never goes down: raised inside the token's change (a save, an
// unchanged one too, after the file is written; a removal), and by a read
// of the token file that finds the host's token changed (an edit by hand,
// another server over the same data directory). A request takes the
// generation before its credential, so one that read the raised
// generation reads the new token; a note is kept only while the host's
// generation is still the one its request took, judged under the lock
// that keeps the note. The generations are one map under a small lock of
// their own, always taken last: a state's lock may be held while it is
// taken, never the other way round.

// hostGens is the hosts' generations, and the token each was last seen
// with (its fingerprint, "" for none), under mu.
type hostGens struct {
	mu    sync.Mutex
	gen   map[string]uint64
	marks map[string]string
}

// of is the host's generation now.
func (g *hostGens) of(host string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gen[host]
}

// current is a check that the host's generation is still gen.
func (g *hostGens) current(host string, gen uint64) func() bool {
	return func() bool { return g.of(host) == gen }
}

// raise raises the host's generation, its token now the one with the
// fingerprint mark ("" for none).
func (g *hostGens) raise(host, mark string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	g.gen[host]++
	g.marks[host] = mark
}

// seen notes the token a read of the credentials found for the host (its
// fingerprint, "" for none): true, its generation raised, when it is
// another than the one seen last; the first seen raises nothing.
func (g *hostGens) seen(host, mark string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	last, ok := g.marks[host]
	g.marks[host] = mark
	if !ok || last == mark {
		return false
	}
	g.gen[host]++
	return true
}

func (g *hostGens) init() {
	if g.gen == nil {
		g.gen, g.marks = map[string]uint64{}, map[string]string{}
	}
}

// tokenChanged raises the host's generation, its token now mark's, then
// forgets every note made under its token: the sync's and the quiet
// refresh's.
func (s *Server) tokenChanged(host, mark string) {
	s.external.gens.raise(host, mark)
	s.forgetHost(host)
}

// forgetHost forgets the notes made under the host's token.
func (s *Server) forgetHost(host string) {
	s.external.sync.forgetHost(host)
	s.external.quiet.forgetHost(host)
}

// ghUse is one request's use of GitHub: the host's generation, taken
// before the credential, and the credential it read then, which the
// request and the work that follows it (a refresh's image read and its
// downloads) use, never read again.
type ghUse struct {
	host string
	gen  uint64
	cred tracker.Credential
}

// takeGitHub takes the host's generation, then its credential (atGitHub's
// door: errItemBusy once the server has begun to stop; credentialFor's
// refusals).
func (s *Server) takeGitHub(ctx context.Context, ref tracker.Ref) (ghUse, error) {
	if s.external.stopping().Err() != nil {
		return ghUse{}, errItemBusy
	}
	u := ghUse{host: ref.Host, gen: s.external.gens.of(ref.Host)}
	c, err := s.credentialFor(ctx, ref)
	if err != nil {
		return ghUse{}, err
	}
	u.cred = c
	if s.external.tookCredential != nil {
		s.external.tookCredential(ref.Host)
	}
	return u, nil
}

// withGitHub runs fn with the use's credential, as atGitHub does: none
// once the server has begun to stop.
func (s *Server) withGitHub(u ghUse, fn func(tracker.Adapter, tracker.Credential) error) error {
	if s.external.stopping().Err() != nil {
		return errItemBusy
	}
	return fn(s.trackers.gh, u.cred)
}

// current is a check that the host's generation is still the use's.
func (s *Server) current(u ghUse) func() bool { return s.external.gens.current(u.host, u.gen) }

// readItemWith is readItem with the use's credential.
func (s *Server) readItemWith(ctx context.Context, u ghUse, ref tracker.Ref, v tracker.Validators) (it tracker.Item, notModified bool, err error) {
	err = s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
		var e error
		it, notModified, e = ad.Read(ctx, c, ref, v)
		return e
	})
	return it, notModified, err
}
