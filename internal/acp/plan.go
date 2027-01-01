// plan.go — thinklink's <thought> block plan -> ACP structured plan notification.
//
// The data source is the thinklink_entry Director publishes every step (kind=thought_plan, Source=director,
// whose content is the raw <thought> text the model wrote). Parsing reuses thinklink.ParseThoughtPlan: TUI /
// plasma lint / the compressor all use it, so no second regex set — format evolution touches one place.
//
// Two send paths (chosen by the capability negotiated in Initialize):
//   - client declared clientCapabilities.plan → plan_update (with planId, the same id replaced wholesale
//     on every send) + plan_removed (when the plan becomes empty). Both are SDK UNSTABLE variants,
//     sent only to clients that declared support.
//   - otherwise → the stable plan variant (acpsdk.UpdatePlan, a full entries array; the protocol
//     meaning is "the client replaces the whole plan with this one").
//
// The plan is session-level state (evolving across steps and turns); "what was last sent" is kept on
// Session. Events still go out through Agent.sessionUpdate — this file never touches conn.
package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
	"yagent/internal/thinklink"
)

// sessionPlanID is the fixed id this adapter gives "this session's plan".
//
// Fixed rather than random: plan_update / plan_removed replace or delete wholesale by id, so resending
// the same id is what updates that plan; a new id each time piles orphan plans in the IDE and
// leaves the old one stuck in a stale state.
const sessionPlanID = "yagent-plan"

// planContentFromEvent decides whether a bus event is "a Director plan" and extracts the thought_plan
// text (parse failures / empty strings are left to the caller as an empty plan).
//
// The criterion is only evt.Source == "director"; the payload's agent field is ignored: when Director
// publishes thinklink_entry, payload["agent"] is "Director" (capitalized, for TUI display) and only
// Source is the unified origin tag (third Publish argument in planner_llm.go / planner_run.go).
//
// Sub-agents (Coding / Repo / DevOps / Browser …) also publish thinklink_entry
// (internal/agents/executor.go), but ACP has a single plan slot — putting a sub-agent's plan
// there would make the IDE plan panel jump between Director and sub-agents, so they are dropped too.
func planContentFromEvent(evt *messaging.MessageEvent) (string, bool) {
	if evt == nil || string(evt.Type) != "thinklink_entry" {
		return "", false
	}
	if evt.Source != directorAgentName {
		return "", false
	}
	m := contentMap(evt.Content)
	if m == nil {
		return "", false
	}
	// kind uses thinklink's own String() rather than the literal "thought_plan": that string is part of
	// the event protocol, so a hard-coded value would silently drop events after a rename.
	if stringField(m, "kind") != thinklink.KindThoughtPlan.String() {
		return "", false // entries such as user_input are not a plan
	}
	return stringField(m, "content"), true
}

// planEntryStatus maps thinklink's three states onto ACP's PlanEntryStatus — one to one, no
// ambiguity: [ ] → pending, [>] → in_progress, [x] → completed. Unknown states fall back to
// pending (better to show "not done yet" than to claim it is complete).
func planEntryStatus(s thinklink.PlanStatus) acpsdk.PlanEntryStatus {
	switch s {
	case thinklink.PlanCurrent:
		return acpsdk.PlanEntryStatusInProgress
	case thinklink.PlanDone:
		return acpsdk.PlanEntryStatusCompleted
	default:
		return acpsdk.PlanEntryStatusPending
	}
}

// planEntryPriority is the "which one matters most" criterion. yagent's <thought> format has no
// priority field; the only structured signal is status, so the in-progress entry (at most one per
// block by convention) is marked high and everything else medium. Never low — pending and done
// entries are equally important in a plan, and down-ranking would push undone items out of sight.
func planEntryPriority(s thinklink.PlanStatus) acpsdk.PlanEntryPriority {
	if s == thinklink.PlanCurrent {
		return acpsdk.PlanEntryPriorityHigh
	}
	return acpsdk.PlanEntryPriorityMedium
}

// planEntries parses the raw thought_plan text into a full ACP entries array.
//
// Empty (len==0) means "no usable plan entries in this block": old free-form markdown blocks,
// blocks with only goal/step and no plan list, and empty-text entries all land here — the caller
// decides whether the plan on the client should be cleared.
func planEntries(content string) []acpsdk.PlanEntry {
	tp := thinklink.ParseThoughtPlan(content)
	if len(tp.Plan) == 0 {
		return nil
	}
	entries := make([]acpsdk.PlanEntry, 0, len(tp.Plan))
	for _, it := range tp.Plan {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue // an empty-text entry is a blank line in the IDE, so drop it
		}
		entries = append(entries, acpsdk.PlanEntry{
			Content:  text,
			Priority: planEntryPriority(it.Status),
			Status:   planEntryStatus(it.Status),
		})
	}
	return entries
}

// planDigest is a stable digest of the entries (content / status / priority joined by NUL, then sha256).
//
// Using a digest instead of storing the previous entries and comparing field by field: the digest is a
// single string field, and future PlanEntry fields (other Meta) will not affect the dedupe criterion —
// dedupe only cares whether "the plan the IDE sees changed". NUL separators keep adjacent fields unambiguous.
func planDigest(entries []acpsdk.PlanEntry) string {
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e.Content))
		h.Write([]byte{0})
		h.Write([]byte(e.Status))
		h.Write([]byte{0})
		h.Write([]byte(e.Priority))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// planIDValue returns this session's plan id (plan_update / plan_removed both point at it).
// An empty value falls back to the default id: a bare Session built in tests never ran newSession.
func (s *Session) planIDValue() acpsdk.PlanId {
	id := s.planID
	if id == "" {
		id = sessionPlanID
	}
	return acpsdk.PlanId(id)
}

// planNotification is the whole criterion for "should this thinklink_entry event send a plan notification".
//
// It reads and writes session plan state, so it is not pure; but it touches nothing beyond s.mu
// (IO is done by HandleEvent after releasing the lock, via agent.sessionUpdate), so plan_test.go
// can pin it table-driven on a bare Session.
//
// ok=false means this event produces no outbound update (not a plan event, content unchanged, or
// no plan to clear).
func (s *Session) planNotification(evt *messaging.MessageEvent) (acpsdk.SessionUpdate, bool) {
	content, ok := planContentFromEvent(evt)
	if !ok {
		return acpsdk.SessionUpdate{}, false
	}
	entries := planEntries(content)

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(entries) == 0 {
		// No usable plan entries in this block (old free markdown / only goal/step): clear the plan on the
		// client. If nothing was ever sent, send nothing — the client has no plan, so a delete
		// notification would only confuse it.
		if !s.planSent {
			return acpsdk.SessionUpdate{}, false
		}
		s.planSent = false
		s.planDigest = ""
		if s.planCapable {
			// plan_removed is an UNSTABLE variant, sent only to clients that declared
			// clientCapabilities.plan in Initialize.
			return acpsdk.SessionUpdate{PlanRemoved: &acpsdk.SessionUpdatePlanRemoved{
				PlanId: s.planIDValue(),
			}}, true
		}
		// Fallback path: the stable plan variant means "the client replaces everything with this", so an empty array clears it.
		// Pass an empty slice, not nil — nil serializes as "entries":null, which is not the schema's array.
		return acpsdk.UpdatePlan([]acpsdk.PlanEntry{}...), true
	}

	digest := planDigest(entries)
	if s.planSent && digest == s.planDigest {
		// Director re-publishes the same <thought> block every step (the plan rarely changes),
		// so without dedupe the IDE would flood.
		return acpsdk.SessionUpdate{}, false
	}
	s.planSent = true
	s.planDigest = digest

	if s.planCapable {
		return acpsdk.SessionUpdate{PlanUpdate: &acpsdk.SessionPlanUpdate{
			Plan: acpsdk.NewPlanUpdateContentItems(s.planIDValue(), entries),
		}}, true
	}
	return acpsdk.UpdatePlan(entries...), true
}

// handleThinklinkEntry is the ACP-side entry for thinklink_entry events (dispatched by HandleEvent).
//
// Like ai_chunk it cannot go into the pure eventToUpdate: the plan criterion reads session-level state
// (sent before?, what was last sent, which variant the client supports). State updates in planNotification
// (under the lock), sending goes out via Agent.sessionUpdate outside it — s.mu is never held across conn.
func (s *Session) handleThinklinkEntry(evt *messaging.MessageEvent) {
	update, ok := s.planNotification(evt)
	if !ok {
		return
	}
	if err := s.agent.sessionUpdate(s, update); err != nil {
		slog.Warn("acp: plan session/update 发送失败", "session", string(s.id), "error", err)
	}
}
