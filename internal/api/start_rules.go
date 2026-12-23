package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/rocksolidlabs/conductor/internal/crew"
	"github.com/rocksolidlabs/conductor/internal/dispatch"
	"github.com/rocksolidlabs/conductor/internal/gitcli"
)

// A project's rules (#1333): in a project with no AGENTS.md or CLAUDE.md at
// its top, the first Start offers to have them written before anything else.
// The offer is made once a project: its answer, yes or no, is kept in the
// data directory as launch/rules.json, beside the last launch and for its
// reason a document of its own: which offers a person has answered here is
// this machine's.

const (
	rulesDoc = "rules.json"
	// maxRulesProjects bounds the projects kept, the oldest answer dropped.
	maxRulesProjects = 1000
	maxRulesDoc      = 64 << 10
	maxRulesBody     = 256
)

// rulesFiles are the files an agent reads a project's rules from.
var rulesFiles = []string{"AGENTS.md", "CLAUDE.md"}

// rulesOffers is the document: the projects, by id, whose offer a person
// answered, the latest last.
type rulesOffers struct {
	V        int      `json:"v"`
	Answered []string `json:"answered"`
}

// readRulesOffers reads the document; the caller holds lastLaunchMu.
func (s *Server) readRulesOffers() (rulesOffers, error) {
	st, err := s.store.Sub("launch")
	if err != nil {
		return rulesOffers{}, err
	}
	var d rulesOffers
	_, err = st.LoadLimit(rulesDoc, &d, maxRulesDoc)
	return d, err
}

// offersRules reports whether Start offers to have the project's rules
// written: its folder and its repository's top hold none of rulesFiles, and
// nobody has answered the offer. What cannot be read offers nothing.
func (s *Server) offersRules(ctx context.Context, pv dispatch.ProjectView) bool {
	if s.store == nil {
		return false
	}
	s.lastLaunchMu.Lock()
	d, err := s.readRulesOffers()
	s.lastLaunchMu.Unlock()
	if err != nil || slices.Contains(d.Answered, pv.Project.ID) {
		return false
	}
	cwd, err := s.resolveCwd(s.planCwd(pv, crew.Crew{}))
	if err != nil {
		return false
	}
	// A folder that is no repository's takes no run: nothing to offer there.
	top, _, err := gitcli.RepoOf(ctx, cwd)
	if err != nil {
		return false
	}
	for _, dir := range []string{cwd, top} {
		for _, name := range rulesFiles {
			if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				return false
			}
		}
	}
	return true
}

// rulesAnsweredRequest is POST /api/launch/rules-answered's body.
type rulesAnsweredRequest struct {
	Project string `json:"project"`
}

// handleRulesAnswered answers POST /api/launch/rules-answered: a person
// answered the project's offer, and it is made no more. Its body is
// {project}, the project's key (at most maxRulesBody bytes, unknown fields
// refused); 204; 404 not_found for no such project; 503 store_unavailable
// without a data directory, or when the answer could not be kept.
func (s *Server) handleRulesAnswered(w http.ResponseWriter, r *http.Request) {
	var req rulesAnsweredRequest
	if err := decodeJSONLimit(w, r, &req, maxRulesBody); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ds, ok := s.dispatchStore(w)
	if !ok {
		return
	}
	pv, err := ds.Project(r.Context(), req.Project)
	if err != nil {
		s.dispatchError(w, "project", err)
		return
	}
	if err := s.keepRulesAnswer(pv.Project.ID); err != nil {
		s.log.Warn("the answer to a project's rules offer is not kept", "err", err)
		writeError(w, http.StatusServiceUnavailable, "store_unavailable", "the answer could not be kept")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// keepRulesAnswer keeps that the project's offer was answered. A document
// that does not read is written anew.
func (s *Server) keepRulesAnswer(project string) error {
	s.lastLaunchMu.Lock()
	defer s.lastLaunchMu.Unlock()
	d, err := s.readRulesOffers()
	if err != nil {
		d = rulesOffers{}
	}
	if slices.Contains(d.Answered, project) {
		return nil
	}
	d.V, d.Answered = 1, append(d.Answered, project)
	d.Answered = d.Answered[max(0, len(d.Answered)-maxRulesProjects):]
	st, err := s.store.Sub("launch")
	if err != nil {
		return err
	}
	return st.SaveWithin(rulesDoc, d, maxRulesDoc)
}
