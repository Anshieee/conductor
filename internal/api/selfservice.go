package api

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/rocksolidlabs/conductor/internal/crew"
	"github.com/rocksolidlabs/conductor/internal/session"
)

// The self-service routes: what an agent may do with its own session's
// token (docs/protocol.md, "Agents that form crews"). Each takes the agent
// token of the session in the path (or the workbench token), refuses a hosted
// session, and is bounded per session: an agent never holds the admin
// token, and what it plans keeps its own session's folder and yolo choice,
// never more, and starts nothing before a person approves it.
const (
	selfCrewsPerHour = 2
	selfLinksPerDay  = 5
	selfLinkMaxTTL   = 24 * time.Hour
	selfLinkTTL      = 2 * time.Hour
	selfRunLogTail   = 50
)

// selfLinkInput is the body of POST /api/sessions/{id}/links.
type selfLinkInput struct {
	TTLSeconds int64  `json:"ttlSeconds"`
	Label      string `json:"label"`
}

// selfCounters bound what each session may do: crews formed per hour,
// links minted per day, links opened per minute (opens.go).
type selfCounters struct {
	mu    sync.Mutex
	crews map[string][]time.Time
	links map[string][]time.Time
	opens map[string][]time.Time
	now   func() time.Time
}

func newSelfCounters() *selfCounters {
	return &selfCounters{crews: map[string][]time.Time{}, links: map[string][]time.Time{}, opens: map[string][]time.Time{}, now: time.Now}
}

// take records one use for id in m within window when fewer than limit are
// there, and reports whether it was allowed.
func (c *selfCounters) take(m map[string][]time.Time, id string, limit int, window time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	var kept []time.Time
	for _, t := range m[id] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		m[id] = kept
		return false
	}
	m[id] = append(kept, now)
	return true
}

// selfSession authenticates a self-service request: the session must be a
// server session and the caller its agent (or the admin); the response is
// written and ok false otherwise.
func (s *Server) selfSession(w http.ResponseWriter, r *http.Request) (*session.Local, bool) {
	if !s.cfg.SelfService() {
		writeError(w, http.StatusForbidden, "self_service_off", "agents may not serve themselves on this server (agents.selfService)")
		return nil, false
	}
	d, ok := s.registry.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return nil, false
	}
	if _, ok := s.attentionPrincipal(w, r, d); !ok {
		return nil, false
	}
	local, ok := d.(*session.Local)
	if !ok {
		writeError(w, http.StatusBadRequest, "hosted_session", "a hosted session cannot form a crew on the server: its working directory is on its own machine")
		return nil, false
	}
	return local, true
}

// handleSelfAddMember adds a member to the calling session's run: 201 {run}.
func (s *Server) handleSelfAddMember(w http.ResponseWriter, r *http.Request) {
	local, ok := s.selfSession(w, r)
	if !ok || brakemanCannot(w, local) {
		return
	}
	runID, _, inRun := s.runs.MemberOf(local.Info().ID)
	if !inRun {
		writeError(w, http.StatusConflict, "no_run", "the session is not a member of a run; form a crew first")
		return
	}
	var body json.RawMessage
	if err := decodeJSONLimit(w, r, &body, maxMemberBody); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var in agentMember
	if aerr := decodeAgentMembers(body, &in); aerr != nil {
		writeAPIError(w, aerr)
		return
	}
	m := in.Member
	cat := s.Catalog()
	if _, ok := cat.Get(m.AgentID); !ok {
		writeError(w, http.StatusBadRequest, "invalid_crew", "unknown agent "+m.AgentID)
		return
	}
	if err := checkLaunch([]crew.Member{m}, cat, s.installedFor(r.Context(), cat, []crew.Member{m}), s.identityFor(r.Context(), cat, []crew.Member{m})); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_crew", err.Error())
		return
	}
	m, unbind, aerr := s.bindMember(runID, m, local)
	if aerr != nil {
		writeAPIError(w, aerr)
		return
	}
	defer unbind()
	ctx, cancel := runContext(r)
	defer cancel()
	if err := s.runs.AddMember(ctx, runID, m); err != nil {
		s.runError(w, "self add member", runID, err)
		return
	}
	run, _ := s.runs.Get(runID)
	local.Record(session.ActivityEntry{Type: session.ActivityStatus, Message: "added " + m.Name + " (" + m.AgentID + ") to the run"})
	writeJSON(w, http.StatusCreated, map[string]any{"run": run})
}

// handleSelfRun answers the calling session's run, its log cut to the last
// selfRunLogTail entries: 200 {run, member}; 404 no_run. A session of a
// comparison's lane gets its lane's view of the run (laneRun) instead,
// whichever token asked.
func (s *Server) handleSelfRun(w http.ResponseWriter, r *http.Request) {
	local, ok := s.selfSession(w, r)
	if !ok {
		return
	}
	switch lane, st := s.laneOf(local); st {
	case inLane:
		if run, ok := s.runs.Get(lane.Run); ok {
			writeJSON(w, http.StatusOK, map[string]any{"run": laneRun(run, lane), "member": lane.Member})
			return
		}
		fallthrough
	case laneUnknown:
		writeLaneClosed(w)
		return
	}
	runID, member, inRun := s.runs.MemberOf(local.Info().ID)
	if !inRun {
		writeError(w, http.StatusNotFound, "no_run", "the session is not a member of a run")
		return
	}
	run, ok := s.runs.Get(runID)
	if !ok {
		writeError(w, http.StatusNotFound, "no_run", "the run is gone")
		return
	}
	if len(run.Log) > selfRunLogTail {
		run.Log = run.Log[len(run.Log)-selfRunLogTail:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "member": member})
}

// handleSelfLink mints a view-only link to the calling session: 201
// {link, token, url}; the TTL defaults to two hours and tops at a day.
func (s *Server) handleSelfLink(w http.ResponseWriter, r *http.Request) {
	local, ok := s.selfSession(w, r)
	if !ok {
		return
	}
	var in selfLinkInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ttl := selfLinkTTL
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	if ttl > selfLinkMaxTTL {
		writeError(w, http.StatusBadRequest, "invalid_request", "ttlSeconds is at most 86400: an agent's link lasts a day at most")
		return
	}
	id := local.Info().ID
	if !s.selfLimits.take(s.selfLimits.links, id, selfLinksPerDay, 24*time.Hour) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "this session has minted its links for the day")
		return
	}
	link, token, err := s.links.Create(id, session.RoleView, in.Label, ttl)
	if err != nil {
		writeLinkError(w, err, err.Error())
		return
	}
	s.recordLink(id, "link created by the agent: "+linkLabelOr(link.Label)+" (view)")
	s.writeLink(w, r, link, token)
}
