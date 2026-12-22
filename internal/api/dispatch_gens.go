package api

import (
	"context"
	"sync"

	"github.com/rocksolidlabs/conductor/internal/tracker"
)

// A token's generation (docs/plans/tracker-linking.md, "Sync", rule 17):
// the server's notes made from GitHub's answers (the lookups' verdicts,
// the issues' not_found waits, the names found another repository's, the
// quiet refresh's admissions and image downloads) and the failures judged
// from a refusal are each made under the token the request used, and a
// token changed since makes them no evidence. So each host has a
// generation, which never goes down, raised only by the server's own
// change of the host's token: a save (an unchanged one too) or a removal.
// The server's token lock (externalState.tokens, a small mutex of its own,
// never the token file's lock, which a save holds while it asks GitHub)
// guards three things together: the token file's write, the generation's
// raise, and the forgetting of the host's notes (tokenChanged); and a
// request takes its credential and the host's generation under it as one
// step (takeGitHub), so no take falls between a change's write and its
// forgetting. The credential serves one read and its downloads; a save or
// a removal after it makes its generation old. A token file edited by
// hand, or changed by another server over the same data directory, raises
// nothing: it is used from the next credential taken (the Limit in rule
// 17). Checks of the generation (current) take only the generations'
// own lock, always last: a notes lock may be held while it is taken,
// never the other way round, and the token lock is never taken while a
// notes lock is held.

// hostGens is the hosts' generations, under mu.
type hostGens struct {
	mu  sync.Mutex
	gen map[string]uint64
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

// raise raises the host's generation.
func (g *hostGens) raise(host string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gen == nil {
		g.gen = map[string]uint64{}
	}
	g.gen[host]++
}

// tokenChanged raises the host's generation, then forgets every note made
// under its token: the sync's and the quiet refresh's. Its caller holds
// the token lock (externalState.tokens), through the token file's write
// when there is one.
func (s *Server) tokenChanged(host string) {
	s.external.gens.raise(host)
	if s.external.forgetting != nil {
		s.external.forgetting(host)
	}
	s.forgetHost(host)
}

// forgetHost forgets the notes made under the host's token.
func (s *Server) forgetHost(host string) {
	s.external.sync.forgetHost(host)
	s.external.quiet.forgetHost(host)
}

// ghUse is one request's use of GitHub: the credential it took and the
// host's generation, taken together under the token lock (takeGitHub),
// which the read and its downloads use, never read again. A use with no
// credential (a take refused) is never current.
type ghUse struct {
	host string
	gen  uint64
	cred tracker.Credential
}

// takeGitHub takes the host's credential and its generation together,
// under the token lock (atGitHub's door first: errItemBusy once the server
// has begun to stop; then credentialFor's refusals, 412 no_token and 500
// credentials_unusable among them, with no use).
func (s *Server) takeGitHub(ctx context.Context, ref tracker.Ref) (ghUse, error) {
	if s.external.stopping().Err() != nil {
		return ghUse{}, errItemBusy
	}
	s.external.tokens.Lock()
	c, err := s.credentialRead(ref)
	u := ghUse{host: ref.Host, gen: s.external.gens.of(ref.Host), cred: c}
	s.external.tokens.Unlock()
	if err != nil {
		if s.external.refusedCredential != nil {
			s.external.refusedCredential(ref.Host)
		}
		return ghUse{}, err
	}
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

// current is a check that the host's generation is still the use's:
// never, for a use with no credential.
func (s *Server) current(u ghUse) func() bool {
	if u.cred.IsZero() {
		return func() bool { return false }
	}
	return s.external.gens.current(u.host, u.gen)
}

// readItemWith is readItem with the use's credential.
func (s *Server) readItemWith(ctx context.Context, u ghUse, ref tracker.Ref, v tracker.Validators) (it tracker.Item, notModified bool, err error) {
	err = s.withGitHub(u, func(ad tracker.Adapter, c tracker.Credential) error {
		var e error
		it, notModified, e = ad.Read(ctx, c, ref, v)
		return e
	})
	return it, notModified, err
}
