// Text views shared by the MCP tools, the hooks and the terminal command.
package bridge

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

func kindSuffix(kind string) string {
	if kind == "task" {
		return " (task)"
	}
	return ""
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func orUnnamed(s string) string {
	if s == "" {
		return "(unnamed)"
	}
	return s
}

func claimsByOwner(s *Store, now int64) (map[string][]Claim, error) {
	rows, err := s.ListClaims(now)
	m := map[string][]Claim{}
	for _, c := range rows {
		m[c.OwnerKey] = append(m[c.OwnerKey], c)
	}
	return m, err
}

// liveState is "busy" or "idle", read from Claude Code's own record of the session.
func liveState(row *Session, env Env) string {
	rec := ReadSessionRecord(row.Pid, env)
	if rec == nil {
		return ""
	}
	if rec.HostSessionID != row.Key && (rec.SessionID == "" || rec.SessionID != row.SessionID) {
		return ""
	}
	return rec.Status
}

// IsListening: a wait for the session's wake-ups runs. Its waiter still runs,
// and is still the bridge: another program may have got its id since.
func IsListening(row *Session) bool {
	return row != nil && row.WaiterPid != 0 && IsAlive(row.WaiterPid) && isBridgeProcess(row.WaiterPid)
}

// reachNote: sessions that started before the bridge was installed have no
// bridge tools; a hook still wakes them, and they answer through the terminal command.
func reachNote(row *Session) string {
	if row.Via == "mcp" || row.Via == "" {
		return ""
	}
	return " · no bridge tools (answers through the terminal command)"
}

func describe(row *Session, claims map[string][]Claim, env Env, now int64) string {
	parts := []string{Label(row), orQ(row.Account), EntrypointLabel(row.Entrypoint), orQ(row.Project)}
	if !IsLive(row, now) {
		if row.ClosedAt != 0 {
			parts = append(parts, "closed "+Stamp(row.ClosedAt, false, now))
		} else {
			parts = append(parts, "last seen "+Stamp(row.LastSeen, false, now))
		}
	} else if row.Entrypoint == CodexEntrypoint {
		parts = append(parts, "last step "+Stamp(row.LastSeen, false, now))
	} else if state := liveState(row, env); state != "" {
		parts = append(parts, state)
	}
	out := strings.Join(parts, " · ") + reachNote(row)
	if row.Status != "" {
		out += "\n    working on: " + row.Status + " (since " + Stamp(row.StatusAt, false, now) + ")"
	}
	if mine := claims[row.Key]; len(mine) > 0 {
		var shown []string
		for i, c := range mine {
			if i == 8 {
				break
			}
			shown = append(shown, c.Label+kindSuffix(c.Kind))
		}
		out += "\n    claimed: " + strings.Join(shown, ", ")
		if len(mine) > 8 {
			out += fmt.Sprintf(", +%d more", len(mine)-8)
		}
	}
	return out
}

func outsideSessions(s *Store, env Env, now int64) ([]SessionRecord, error) {
	rows, err := s.ListSessions(now - CodexLiveMS)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, r := range rows {
		known[r.Key] = true
		if r.SessionID != "" {
			known[r.SessionID] = true
		}
	}
	var out []SessionRecord
	for _, rec := range RunningSessionRecords(env) {
		if (rec.HostSessionID == "" || !known[rec.HostSessionID]) && (rec.SessionID == "" || !known[rec.SessionID]) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func WhoText(s *Store, env Env, selfKey string, includeClosed bool, now int64) (string, error) {
	since := now - CodexLiveMS
	if includeClosed {
		since = now - 24*3600_000
	}
	all, err := s.ListSessions(since)
	if err != nil {
		return "", err
	}
	claims, err := claimsByOwner(s, now)
	if err != nil {
		return "", err
	}
	var lines []string
	var me *Session
	if selfKey != "" {
		if me, err = s.Session(selfKey); err != nil {
			return "", err
		}
	}
	if me != nil {
		lines = append(lines, "You: "+describe(me, claims, env, now), "")
	}
	var others []Session
	for i := range all {
		if (includeClosed || IsLive(&all[i], now)) && all[i].Key != selfKey {
			others = append(others, all[i])
		}
	}
	if len(others) > 0 {
		head := "Sessions"
		if me != nil {
			head = "Other sessions"
		}
		lines = append(lines, fmt.Sprintf("%s on the bridge (%d):", head, len(others)))
	} else {
		other := ""
		if me != nil {
			other = "other "
		}
		lines = append(lines, "No "+other+"session is on the bridge right now.")
	}
	for i := range others {
		lines = append(lines, "- "+describe(&others[i], claims, env, now))
	}
	outside, err := outsideSessions(s, env, now)
	if err != nil {
		return "", err
	}
	codex := me != nil && me.Entrypoint == CodexEntrypoint
	if len(outside) > 0 {
		until := " Until then the built-in SendMessage reaches them (it works across accounts on this computer)."
		if codex {
			until = ""
		}
		lines = append(lines, "", fmt.Sprintf("Running but not on the bridge yet (%d): they join at the end of their next turn.%s", len(outside), until))
		for _, rec := range outside {
			folder := "?"
			if rec.Cwd != "" {
				folder = filepath.Base(rec.Cwd)
			}
			lines = append(lines, "- "+orUnnamed(rec.Name)+" · "+EntrypointLabel(rec.Entrypoint)+" · "+folder+" · "+orQ(rec.Status))
		}
	}
	open, err := s.ListHandoffs(false)
	if err != nil {
		return "", err
	}
	if len(open) > 0 {
		lines = append(lines, "", HandoffsText(open, now))
	}
	if codex {
		lines = append(lines, "", "send_message reaches any of them by name or [id], and an idle one wakes up for it. What any session asked, ran, tested or saw: read_session.")
	} else {
		lines = append(lines, "", "Live exchange with a running session: the built-in SendMessage to its name. What any session asked, ran, tested or saw: read_session.")
	}
	return strings.Join(lines, "\n"), nil
}

func ClaimsText(s *Store, now int64) (string, error) {
	rows, err := s.ListClaims(now)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "No active claims.", nil
	}
	lines := []string{fmt.Sprintf("Active claims (%d):", len(rows))}
	for _, c := range rows {
		until := ""
		if c.ExpiresAt != 0 {
			until = ", until " + Stamp(c.ExpiresAt, false, now)
		}
		note := ""
		if c.Note != "" {
			note = " - " + c.Note
		}
		lines = append(lines, "- "+c.Label+kindSuffix(c.Kind)+" · "+orUnnamed(c.OwnerName)+" ["+c.OwnerShort+"] ("+orQ(c.OwnerAccount)+") · since "+Stamp(c.CreatedAt, false, now)+until+note)
	}
	return strings.Join(lines, "\n"), nil
}

func NotesText(s *Store, now int64) (string, error) {
	rows, err := s.ListNotes()
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "No notes yet. Any session can start one with write_note.", nil
	}
	lines := []string{fmt.Sprintf("Shared notes (%d):", len(rows))}
	for _, n := range rows {
		lines = append(lines, fmt.Sprintf("- %s · v%d · %d characters · %s by %s", n.Name, n.Version, n.Size, Stamp(n.UpdatedAt, false, now), n.UpdatedBy))
	}
	return strings.Join(lines, "\n"), nil
}

func NoteText(n *Note, now int64) string {
	return fmt.Sprintf("Note \"%s\" · v%d · %s by %s\n\n%s", n.Name, n.Version, Stamp(n.UpdatedAt, false, now), n.UpdatedBy, n.Body)
}

func MessageText(m *Message, selfKey string, now int64) string {
	from := m.FromLabel
	if m.FromKey == selfKey {
		from = "you"
	}
	to := m.ToLabel
	if m.ToKey == "" {
		to = "everyone"
	} else if m.ToKey == selfKey {
		to = "you"
	}
	answers := ""
	if m.ReplyTo != 0 {
		answers = " · answers #" + strconv.FormatInt(m.ReplyTo, 10)
	}
	return fmt.Sprintf("#%d · %s · from %s · to %s%s\n%s", m.ID, Stamp(m.CreatedAt, false, now), from, to, answers, m.Body)
}

func HandoffsText(rows []Handoff, now int64) string {
	if len(rows) == 0 {
		return "No open handoffs."
	}
	lines := []string{fmt.Sprintf("Handoffs (%d):", len(rows))}
	anyOpen := false
	for _, h := range rows {
		state := "cancelled"
		switch h.Status {
		case "open":
			state = "open"
			anyOpen = true
		case "taken":
			state = "taken by " + h.TakenLabel + " " + Stamp(h.TakenAt, false, now)
		}
		forWho := ""
		if h.ForAccount != "" {
			forWho = " · for " + h.ForAccount
		}
		lines = append(lines, fmt.Sprintf("- #%d \"%s\" · from %s (%s) · %s · %s%s · %s", h.ID, h.Title, h.FromLabel, orQ(h.FromAccount), orQ(h.Project), Stamp(h.CreatedAt, false, now), forWho, state))
	}
	if anyOpen {
		lines = append(lines, "take_handoff with the number continues one.")
	}
	return strings.Join(lines, "\n")
}

func handoffResources(h *Handoff) []Resource {
	var list []Resource
	raw := h.Resources
	if raw == "" {
		raw = "[]"
	}
	json.Unmarshal([]byte(raw), &list)
	return list
}

func HandoffText(h *Handoff, now int64) string {
	branch := ""
	if h.Branch != "" {
		branch = ", branch " + h.Branch
		if h.Head != "" {
			branch += " at " + h.Head
		}
	}
	lines := []string{
		fmt.Sprintf("Handoff #%d: %s", h.ID, h.Title),
		fmt.Sprintf("From %s (%s), %s. Project %s%s.", h.FromLabel, orQ(h.FromAccount), Stamp(h.CreatedAt, false, now), orQ(h.Project), branch),
	}
	if h.Cwd != "" {
		lines = append(lines, "Its folder: "+h.Cwd)
	}
	if h.TranscriptPath != "" {
		lines = append(lines, "Its whole conversation (read the end of it for detail): "+h.TranscriptPath)
	}
	if resources := handoffResources(h); len(resources) > 0 {
		var held []string
		for _, r := range resources {
			held = append(held, r.Label+kindSuffix(r.Kind))
		}
		lines = append(lines, "Files and tasks it held: "+strings.Join(held, ", "))
	}
	lines = append(lines, "", h.Body)
	return strings.Join(lines, "\n")
}

// AwarenessText is what a new session learns at start: who it is and who else is working.
func AwarenessText(s *Store, selfKey string, now int64) (string, error) {
	me, err := s.Session(selfKey)
	if err != nil {
		return "", err
	}
	live, err := s.LiveSessions(now)
	if err != nil {
		return "", err
	}
	var others []Session
	for _, r := range live {
		if r.Key != selfKey {
			others = append(others, r)
		}
	}
	claims, err := claimsByOwner(s, now)
	if err != nil {
		return "", err
	}
	open, err := s.ListHandoffs(false)
	if err != nil {
		return "", err
	}
	unread := 0
	if me != nil {
		if unread, err = s.UnreadCount(selfKey); err != nil {
			return "", err
		}
	}
	var lines []string
	if me != nil {
		lines = append(lines, "claude-bridge: you are "+Label(me)+" on "+orQ(me.Account)+"; other sessions on this computer (every account) can reach you by that name or [id].")
	} else {
		lines = append(lines, "claude-bridge: sessions on this computer (every account) can talk through the bridge.")
	}
	if len(others) > 0 {
		lines = append(lines, fmt.Sprintf("Working now (%d):", len(others)))
		for i := range others {
			if i == 10 {
				break
			}
			r := &others[i]
			status := ""
			if r.Status != "" {
				status = " · working on: " + r.Status
			}
			held := ""
			if mine := claims[r.Key]; len(mine) > 0 {
				var labels []string
				for j, c := range mine {
					if j == 4 {
						break
					}
					labels = append(labels, c.Label)
				}
				held = " · claimed: " + strings.Join(labels, ", ")
				if len(mine) > 4 {
					held += "…"
				}
			}
			lines = append(lines, "- "+Label(r)+" · "+orQ(r.Account)+" · "+orQ(r.Project)+status+held)
		}
		if len(others) > 10 {
			lines = append(lines, fmt.Sprintf("- and %d more (who lists them).", len(others)-10))
		}
	}
	if len(open) > 0 {
		lines = append(lines, HandoffsText(open, now))
	}
	if unread > 0 {
		plural := "s"
		if unread == 1 {
			plural = ""
		}
		lines = append(lines, fmt.Sprintf("You have %d unread message%s (read_messages).", unread, plural))
	}
	if len(others) > 0 || len(open) > 0 {
		lines = append(lines, "Before you change files, check they are not claimed by another session, and claim yours.")
	}
	if me != nil && me.Entrypoint == CodexEntrypoint {
		lines = append(lines, "read_session shows what any session on this computer was asked, ran, tested, changed or saw; send_message reaches any of them, and an idle one wakes up for it. Messages for you arrive at the end of your turn; when you are idle, the bridge wakes you for them with a short turn.")
	} else {
		lines = append(lines, "read_session shows what any session on this computer was asked, ran, tested, changed or saw; the built-in SendMessage reaches running sessions of every account.")
	}
	return strings.Join(lines, "\n"), nil
}
