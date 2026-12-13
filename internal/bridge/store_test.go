// The part that keeps messages, notes and claims (test/store.test.js).
package bridge

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

func unreadCount(t *testing.T, s *Store, key string) int {
	t.Helper()
	n, err := s.UnreadCount(key)
	mustOK(t, err)
	return n
}

func unreadIDs(t *testing.T, s *Store, key string) []int64 {
	t.Helper()
	list, err := s.Unread(key)
	mustOK(t, err)
	var ids []int64
	for _, m := range list {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestDirectMessageWaitsUntilReadOnceAndSurvivesARestart(t *testing.T) {
	file := tempDB(t)
	s := openTest(t, file)
	a := join(t, s, "local_aaaa1111-0000", "Alpha", "alpha@", 0)
	b := join(t, s, "local_bbbb2222-0000", "Beta", "beta@", 0)
	id, err := s.Send(a, b, "Salut! Diacritice: ăâîșț ĂÂÎȘȚ", true, 0, NowMS())
	mustOK(t, err)
	eq(t, unreadCount(t, s, b.Key), 1)
	eq(t, unreadCount(t, s, a.Key), 0, "the sender does not get its own message")
	list, err := s.Unread(b.Key)
	mustOK(t, err)
	eq(t, list[0].ID, id)
	eq(t, list[0].Body, "Salut! Diacritice: ăâîșț ĂÂÎȘȚ")
	eq(t, list[0].FromLabel, "Alpha [aaaa11] (alpha@)")
	s.Close()

	again := openTest(t, file) // another process, or the next day
	defer again.Close()
	eq(t, unreadCount(t, again, b.Key), 1, "still unread after reopening the file")
	mustOK(t, again.MarkRead(b.Key, []int64{id}, NowMS()))
	eq(t, unreadCount(t, again, b.Key), 0)
	mustOK(t, again.MarkRead(b.Key, []int64{id}, NowMS())) // reading twice changes nothing
	recentB, _ := again.Recent(b.Key, 20)
	eq(t, len(recentB), 1, "history keeps read messages")
	recentA, _ := again.Recent(a.Key, 20)
	eq(t, len(recentA), 1, "the sender sees it in its history")
}

func TestAMessageToAClosedSessionWaitsForItToComeBack(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_aaaa", "Alpha", "", 0)
	b := join(t, s, "local_bbbb", "Beta", "", 0)
	mustOK(t, s.CloseSession(b.Key, NowMS()))
	closed, _ := s.Session(b.Key)
	_, err := s.Send(a, closed, "for later", true, 0, NowMS())
	mustOK(t, err)
	join(t, s, "local_bbbb", "Beta", "", 0) // its bridge starts again
	list, _ := s.Unread(b.Key)
	eq(t, len(list), 1)
	eq(t, list[0].Body, "for later")
}

func TestAMessageToEveryoneReachesTheOthersNotTheSenderAndNotLaterSessions(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	id, err := s.Send(a, nil, "Do not push main for an hour.", true, 0, t0+10)
	mustOK(t, err)
	c := join(t, s, "local_c", "Gamma", "gamma@", t0+20)
	eq(t, unreadIDs(t, s, b.Key), []int64{id})
	eq(t, unreadCount(t, s, a.Key), 0)
	eq(t, unreadCount(t, s, c.Key), 0, "joined after it was sent")
	mustOK(t, s.MarkRead(b.Key, []int64{id}, NowMS()))
	eq(t, unreadCount(t, s, b.Key), 0, "read by one session")
	d := join(t, s, "local_d", "Delta", "delta@", t0) // joined before: still unread for it
	eq(t, unreadCount(t, s, d.Key), 1)
}

func TestSessionsAreFoundByIDNameOrStartAndAmbiguityIsRefused(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	join(t, s, "local_1a2b3c4d-1111", "Forum: post editor", "", 0)
	join(t, s, "local_9f8e7d6c-2222", "Forum: sections", "", 0)
	join(t, s, "f00dbabe-3333", "Terminal work", "term@", 0)
	now := NowMS()
	for target, want := range map[string]string{
		"1a2b3c":                      "local_1a2b3c4d-1111",
		"Forum: post editor [1a2b3c]": "local_1a2b3c4d-1111",
		"forum: SECTIONS":             "local_9f8e7d6c-2222",
		"f00dbabe-3333":               "f00dbabe-3333",
		"terminal":                    "f00dbabe-3333",
	} {
		hit, err := s.Resolve(target, now)
		mustOK(t, err)
		eq(t, hit.Key, want, target)
	}
	_, err := s.Resolve("Forum", now)
	mustFail(t, err, "several sessions")
	_, err = s.Resolve("nobody", now)
	eq(t, IsBridgeError(err), true)
	_, err = s.Resolve("", now)
	eq(t, IsBridgeError(err), true)
}

func TestEmptyOversizedAndSelfAddressedMessagesAreRefused(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_a", "Alpha", "", 0)
	b := join(t, s, "local_b", "Beta", "", 0)
	_, err := s.Send(a, b, "   ", true, 0, NowMS())
	mustFail(t, err, "empty")
	_, err = s.Send(a, b, strings.Repeat("x", MaxMessage+1), true, 0, NowMS())
	mustFail(t, err, "limit")
	_, err = s.Send(a, a, "hi", true, 0, NowMS())
	mustFail(t, err, "you")
	eq(t, unreadCount(t, s, b.Key), 0, "nothing was stored")
}

func wakeIDs(t *testing.T, s *Store, key string, now int64) []int64 {
	t.Helper()
	rows, err := s.TakeWake(key, now)
	mustOK(t, err)
	ids := []int64{}
	for _, m := range rows {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestWakeUpsOnlyDirectMessagesThatAskEachOnceWithAGap(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	_, err := s.Send(a, nil, "to everyone", true, 0, t0)
	mustOK(t, err)
	_, err = s.Send(a, b, "no hurry", false, 0, t0)
	mustOK(t, err)
	eq(t, wakeIDs(t, s, b.Key, t0), []int64{}, "neither of those wakes anyone")

	first, _ := s.Send(a, b, "please look", true, 0, t0+1)
	eq(t, wakeIDs(t, s, b.Key, t0+2), []int64{first})
	eq(t, wakeIDs(t, s, b.Key, t0+3), []int64{}, "one message wakes once")

	second, _ := s.Send(a, b, "and this", true, 0, t0+4)
	eq(t, wakeIDs(t, s, b.Key, t0+5), []int64{}, "too soon after the last wake-up")
	eq(t, wakeIDs(t, s, b.Key, t0+2+WakeGapMS), []int64{second})

	third, _ := s.Send(a, b, "read before the wake-up", true, 0, t0+3*WakeGapMS)
	mustOK(t, s.MarkRead(b.Key, []int64{third}, NowMS()))
	eq(t, wakeIDs(t, s, b.Key, t0+4*WakeGapMS), []int64{}, "already read: no wake-up")
}

func TestNotesReplaceAppendWithAStampVersionCheckDelete(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	now := NowMS()
	r1, err := s.WriteNote(NoteWrite{Name: "Plan forum", Text: "Pasul 1: secțiuni", By: "Alpha [aaaa11]"}, now)
	mustOK(t, err)
	n, _ := s.ReadNote("plan forum")
	eq(t, []any{r1.Version, n.Body}, []any{int64(1), "Pasul 1: secțiuni"}, "names ignore case")
	r2, err := s.WriteNote(NoteWrite{Name: "plan forum", Text: "Pasul 2: editor", Mode: "append", By: "Beta [bbbb22]"}, now)
	mustOK(t, err)
	eq(t, r2.Version, int64(2))
	n, _ = s.ReadNote("Plan forum")
	lines := strings.Split(n.Body, "\n")
	eq(t, lines[0], "Pasul 1: secțiuni")
	if !regexp.MustCompile(`^\[\d\d-\d\d \d\d:\d\d Beta \[bbbb22\]\] Pasul 2: editor$`).MatchString(lines[1]) {
		t.Fatalf("appended line %q", lines[1])
	}
	one, two := int64(1), int64(2)
	_, err = s.WriteNote(NoteWrite{Name: "Plan forum", Text: "stale", IfVersion: &one, By: "Alpha"}, now)
	mustFail(t, err, "version 2, not 1")
	r3, err := s.WriteNote(NoteWrite{Name: "Plan forum", Text: "fresh", IfVersion: &two, By: "Alpha"}, now)
	mustOK(t, err)
	eq(t, r3.Version, int64(3))
	notes, _ := s.ListNotes()
	eq(t, len(notes), 1)
	_, err = s.WriteNote(NoteWrite{Name: "", Text: "x", By: "Alpha"}, now)
	mustFail(t, err, "name")
	_, err = s.WriteNote(NoteWrite{Name: "x", Text: "  ", By: "Alpha"}, now)
	mustFail(t, err, "empty")
	del, err := s.WriteNote(NoteWrite{Name: "PLAN FORUM", Mode: "delete", By: "Alpha"}, now)
	mustOK(t, err)
	eq(t, del.Deleted, true)
	gone, err := s.ReadNote("Plan forum")
	mustOK(t, err)
	eq(t, gone == nil, true)
}

func ownerKeys(list []ClaimConflict) []string {
	var out []string
	for _, c := range list {
		out = append(out, c.Claim.OwnerKey)
	}
	return out
}

func claimLabels(list []Claim) []string {
	out := []string{}
	for _, c := range list {
		out = append(out, c.Label)
	}
	return out
}

func TestClaimsAllOrNothingReleaseFoldersStaleOwners(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	main, _ := fakeRepoWithWorktree(t)
	file := mustRes(t)(PathResource("src/app.js", main))
	folder := mustRes(t)(PathResource("src/", main))
	task := mustRes(t)(TaskResource("Push   MAIN"))

	r, err := s.Claim(a, []Resource{file, task}, "editor", 0, t0)
	mustOK(t, err)
	eq(t, r.OK, true)
	r, _ = s.Claim(a, []Resource{file}, "", 0, t0)
	eq(t, r.OK, true, "claiming your own again is fine")

	clash, _ := s.Claim(b, []Resource{mustRes(t)(PathResource("src/other.js", main)), mustRes(t)(TaskResource("push main"))}, "", 0, t0)
	eq(t, clash.OK, false)
	eq(t, ownerKeys(clash.Conflicts), []string{"local_a"})
	listed, _ := s.ListClaims(t0)
	for _, c := range listed {
		if c.OwnerKey == "local_b" {
			t.Fatal("nothing of it was claimed")
		}
	}

	r, _ = s.Claim(b, []Resource{folder}, "", 0, t0)
	eq(t, r.OK, false, "a folder that holds a claimed file")
	removed, _ := s.Release(b, []string{file.Resource}, false, false)
	eq(t, len(removed), 0, "not yours to release")
	removed, _ = s.Release(a, []string{file.Resource}, false, false)
	eq(t, claimLabels(removed), []string{file.Label})
	r, _ = s.Claim(b, []Resource{folder}, "", 0, t0)
	eq(t, r.OK, true)
	r, _ = s.Claim(a, []Resource{file}, "", 0, t0)
	eq(t, r.OK, false, "the folder covers the file now")

	// Beta's bridge stops checking in (the window was closed without a clean exit).
	later := t0 + LiveMS + 1
	join(t, s, "local_a", "Alpha", "alpha@", later)
	listed, _ = s.ListClaims(later)
	eq(t, len(listed), 1, "only Alpha's task is still shown")
	alpha, _ := s.Session("local_a")
	r, _ = s.Claim(alpha, []Resource{file}, "", 0, later)
	eq(t, r.OK, true, "a stale claim does not block")

	// force takes over another session's claim
	c := join(t, s, "local_c", "Gamma", "gamma@", later)
	forced, _ := s.Release(c, []string{task.Resource}, false, true)
	eq(t, len(forced), 1)
	eq(t, forced[0].OwnerKey, "local_a")
}

func TestClaimsEndWithACleanExitAndAfterTheirMinutes(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	_, err := s.Claim(a, []Resource{mustRes(t)(TaskResource("deploy"))}, "", 0, t0)
	mustOK(t, err)
	_, err = s.Claim(b, []Resource{mustRes(t)(TaskResource("migrations"))}, "", 1, t0)
	mustOK(t, err)
	mustOK(t, s.CloseSession(a.Key, t0))
	listed, _ := s.ListClaims(t0)
	eq(t, claimLabels(listed), []string{"migrations"})
	listed, _ = s.ListClaims(t0 + 61_000)
	eq(t, claimLabels(listed), []string{})
}

func TestAPanicInsideATransactionLeavesNoTransactionOpen(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	func() {
		defer func() { recover() }()
		s.tx(func() error { panic("a bug in a tool") })
	}()
	mustOK(t, s.tx(func() error { return nil }))
}

// Arguments as models send them: minutes that are not whole, a wake written as
// text, an empty "next".
func TestToolArgumentsModelsGetWrongAreReadOrRefusedClearly(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	b := join(t, s, "local_b2", "Beta", "beta@", 0)
	alpha := &Bridge{env: Env{}, Store: s, via: "mcp", Self: inputOf(a)}
	text := func(r ToolResult) string { return r.Content[0]["text"].(string) }

	match(t, text(alpha.Call("claim", map[string]any{"tasks": []string{"quick look"}, "minutes": 0.5})), `They free themselves in 1 minute\.$`)
	mine, _ := s.ClaimsOf(a.Key, NowMS())
	eq(t, len(mine), 1)
	eq(t, mine[0].ExpiresAt > NowMS() && mine[0].ExpiresAt <= NowMS()+60_000, true, "a minute, not for ever")
	for _, bad := range []any{-3, "abc"} {
		r := alpha.Call("claim", map[string]any{"tasks": []string{"other"}, "minutes": bad})
		eq(t, r.IsError, true)
		match(t, text(r), `^"minutes" is how long`)
	}
	match(t, text(alpha.Call("claim", map[string]any{"tasks": []string{"long one"}, "minutes": "90"})), `in 90 minutes\.$`)

	alpha.Call("send_message", map[string]any{"to": "b2", "text": "no need to wake", "wake": "false"})
	eq(t, wakeIDs(t, s, b.Key, NowMS()), []int64{}, `wake "false" written as text`)
	alpha.Call("send_message", map[string]any{"to": "b2", "text": "wake up"})
	eq(t, len(wakeIDs(t, s, b.Key, NowMS())), 1)

	r := alpha.Call("handoff", map[string]any{"title": "Work", "next": " "})
	eq(t, r.IsError, true)
	match(t, text(r), `^Write in "next"`)
}

// The session's tools (its MCP server) restarting close and reopen it within
// seconds: it keeps its claims and its waiter. After a real close they end.
func TestAQuickReconnectKeepsTheClaimsARealCloseEndsThem(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	_, err := s.Claim(a, []Resource{mustRes(t)(TaskResource("deploy"))}, "", 0, t0)
	mustOK(t, err)
	mustOK(t, s.SetWaiter(a.Key, 4242))
	mustOK(t, s.CloseSession(a.Key, t0))
	held, _ := s.ListClaims(t0)
	eq(t, claimLabels(held), []string{}, "closed: its claims stop counting at once")
	w, _ := s.WaiterOf(a.Key)
	eq(t, w, int64(4242), "its waiter keeps waiting")
	_, err = s.UpsertSession(inputOf(a), t0+5_000)
	mustOK(t, err)
	held, _ = s.ListClaims(t0 + 5_000)
	eq(t, claimLabels(held), []string{"deploy"}, "back within a minute: the same claims")

	mustOK(t, s.CloseSession(a.Key, t0+10_000))
	later := t0 + 10_000 + ReopenMS + 1
	_, err = s.UpsertSession(inputOf(a), later)
	mustOK(t, err)
	mine, _ := s.ClaimsOf(a.Key, later)
	eq(t, len(mine), 0, "back after a real close: they ended")

	_, err = s.Claim(b, []Resource{mustRes(t)(TaskResource("migrations"))}, "", 0, t0)
	mustOK(t, err)
	mustOK(t, s.CloseSession(b.Key, t0))
	tidied, err := s.Tidy(t0 + ReopenMS + 1)
	mustOK(t, err)
	eq(t, tidied, true)
	mine, _ = s.ClaimsOf(b.Key, t0)
	eq(t, len(mine), 0, "the housekeeping ends those of sessions that never came back")
}

func TestTheSameFileInTwoWorktreesIsOneClaim(t *testing.T) {
	main, wt := fakeRepoWithWorktree(t)
	inMain := mustRes(t)(PathResource("src/app.js", main))
	inWorktree := mustRes(t)(PathResource("src/app.js", wt))
	eq(t, inMain.Resource, inWorktree.Resource)
	eq(t, inMain.Label, "repo/src/app.js")
	dir := mustRes(t)(PathResource("src", wt))
	eq(t, dir.Kind, "folder")
	eq(t, strings.HasSuffix(dir.Resource, "/"), true)
	if runtime.GOOS == "windows" {
		eq(t, mustRes(t)(PathResource(`SRC\App.js`, main)).Resource, inMain.Resource, "Windows paths ignore case and slashes")
	}
}

func TestAStorageFileFromTheFirstVersionIsUpgradedInPlace(t *testing.T) {
	file := tempDB(t)
	old, err := sql.Open("sqlite", file)
	mustOK(t, err)
	_, err = old.Exec(`CREATE TABLE sessions (key TEXT PRIMARY KEY, short TEXT NOT NULL, session_id TEXT, name TEXT, account TEXT, entrypoint TEXT, cwd TEXT, project TEXT, pid INTEGER,
    first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, closed_at INTEGER, status TEXT, status_at INTEGER, last_wake_at INTEGER, waiter_pid INTEGER);
    INSERT INTO sessions (key, short, name, first_seen, last_seen) VALUES ('local_old', 'old', 'Old one', 1, 1);`)
	mustOK(t, err)
	old.Close()
	s := openTest(t, file)
	v, err := s.UserVersion()
	mustOK(t, err)
	eq(t, v, SchemaVersion)
	row, _ := s.Session("local_old")
	eq(t, row.Name, "Old one")
	eq(t, row.Via, "")
	open, _ := s.ListHandoffs(false)
	eq(t, len(open), 0)
	s.Close()
	again := openTest(t, file) // a second open finds nothing to do
	defer again.Close()
	row, _ = again.Session("local_old")
	eq(t, row.Name, "Old one")
}

func TestHowASessionReachesTheBridge(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	via := func(v string) func(*SessionInput) { return func(in *SessionInput) { in.Via = v } }
	viaOf := func() string { row, _ := s.Session("local_v"); return row.Via }
	join(t, s, "local_v", "V", "v@", 0, via("hook"))
	eq(t, viaOf(), "hook")
	join(t, s, "local_v", "V", "v@", 0, via("terminal"))
	eq(t, viaOf(), "terminal")
	join(t, s, "local_v", "V", "v@", 0, via("hook"))
	eq(t, viaOf(), "terminal", "a hook does not take it back")
	join(t, s, "local_v", "V", "v@", 0, via("mcp"))
	join(t, s, "local_v", "V", "unknown", 0, via("terminal"))
	row, _ := s.Session("local_v")
	eq(t, []string{row.Via, row.Account}, []string{"mcp", "v@"}, "and an unknown account does not hide a known one")
}

func resourceLabels(list []Resource) []string {
	out := []string{}
	for _, r := range list {
		out = append(out, r.Label)
	}
	return out
}

func TestHandoffsOpenTakenOnceWithClaimsCancelledOnlyByAuthor(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	c := join(t, s, "local_c", "Gamma", "gamma@", t0)
	main, _ := fakeRepoWithWorktree(t)
	file := mustRes(t)(PathResource("src/app.js", main))
	_, err := s.Claim(a, []Resource{file, mustRes(t)(TaskResource("release notes"))}, "", 0, t0)
	mustOK(t, err)
	id, err := s.CreateHandoff(HandoffInput{From: a, Title: "Checkout form", Body: "Done: layout\nNext: tests", ForAccount: "beta@", Cwd: main, Branch: "feature/x", Head: "abc1234"}, t0)
	mustOK(t, err)
	open, _ := s.ListHandoffs(false)
	eq(t, len(open), 1)
	eq(t, []any{open[0].ID, open[0].Status, open[0].ForAccount}, []any{id, "open", "beta@"})
	_, err = s.TakeHandoff(id, a, NowMS())
	mustFail(t, err, "your own")
	_, err = s.CancelHandoff(id, b, NowMS())
	mustFail(t, err, "only it can cancel")

	r, err := s.TakeHandoff(id, b, t0+1000)
	mustOK(t, err)
	eq(t, resourceLabels(r.Moved), []string{file.Label, "release notes"})
	mine, _ := s.ClaimsOf(b.Key, NowMS())
	eq(t, claimLabels(mine), []string{file.Label, "release notes"})
	theirs, _ := s.ClaimsOf(a.Key, NowMS())
	eq(t, len(theirs), 0)
	_, err = s.TakeHandoff(id, c, NowMS())
	mustFail(t, err, `already taken by Beta \[b\]`)
	open, _ = s.ListHandoffs(false)
	eq(t, len(open), 0, "no longer open")
	all, _ := s.ListHandoffs(true)
	eq(t, all[0].TakenBy, "local_b")

	id2, err := s.CreateHandoff(HandoffInput{From: b, Title: "Second", Body: "Next: x"}, NowMS())
	mustOK(t, err)
	h, err := s.CancelHandoff(id2, b, NowMS())
	mustOK(t, err)
	eq(t, h.ID, id2)
	_, err = s.TakeHandoff(id2, c, NowMS())
	mustFail(t, err, "cancelled")
	_, err = s.TakeHandoff(999, c, NowMS())
	mustFail(t, err, "no handoff #999")
	_, err = s.CreateHandoff(HandoffInput{From: a, Title: " ", Body: "x"}, NowMS())
	mustFail(t, err, "title")
}

func TestAHandoffWhoseAuthorClosedIsClaimedAfreshUnlessTaken(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	c := join(t, s, "local_c", "Gamma", "gamma@", t0)
	_, err := s.Claim(a, []Resource{mustRes(t)(TaskResource("one")), mustRes(t)(TaskResource("two"))}, "", 0, t0)
	mustOK(t, err)
	id, err := s.CreateHandoff(HandoffInput{From: a, Title: "Two tasks", Body: "Next: both"}, t0)
	mustOK(t, err)
	mustOK(t, s.CloseSession(a.Key, t0)) // its claims end with it
	_, err = s.Claim(c, []Resource{mustRes(t)(TaskResource("two"))}, "", 0, t0)
	mustOK(t, err)
	r, err := s.TakeHandoff(id, b, t0)
	mustOK(t, err)
	eq(t, []int{len(r.Moved), len(r.Claimed), len(r.Conflicts)}, []int{0, 0, 1}, "all or nothing, and the clash is reported")
	mine, _ := s.ClaimsOf(b.Key, NowMS())
	eq(t, len(mine), 0)
}

func TestWakeUpsStopForTheHourAfterTooManyWhileMessagesStillArrive(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	woken := 0
	for i := 0; i < MaxWakesPerHour+5; i++ {
		at := t0 + int64(i)*(WakeGapMS+1)
		_, err := s.Send(a, b, fmt.Sprintf("ping %d", i), true, 0, at)
		mustOK(t, err)
		if len(wakeIDs(t, s, b.Key, at)) > 0 {
			woken++
		}
	}
	eq(t, woken, MaxWakesPerHour)
	eq(t, unreadCount(t, s, b.Key), MaxWakesPerHour+5, "every message is still there")
}

func TestHousekeepingDropsOldThingsAtMostEvery6Hours(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	day := int64(24 * 3600_000)
	now := NowMS()
	old := now - (KeepDays+1)*day
	a := join(t, s, "local_a", "Alpha", "alpha@", old)
	b := join(t, s, "local_b", "Beta", "beta@", now)
	_, err := s.Send(a, b, "old", true, 0, old)
	mustOK(t, err)
	_, err = s.Send(b, a, "new", true, 0, now)
	mustOK(t, err)
	h, err := s.CreateHandoff(HandoffInput{From: a, Title: "Old", Body: "Next: x"}, old)
	mustOK(t, err)
	_, err = s.CancelHandoff(h, a, old)
	mustOK(t, err)
	_, err = s.WriteNote(NoteWrite{Name: "keep me", Text: "notes stay", By: "Alpha"}, old)
	mustOK(t, err)
	done, err := s.Tidy(now)
	mustOK(t, err)
	eq(t, done, true)
	bodies, _ := s.QueryStrings("SELECT body FROM messages")
	eq(t, bodies, []string{"new"})
	all, _ := s.ListHandoffs(true)
	eq(t, len(all), 0)
	gone, _ := s.Session("local_a")
	eq(t, gone == nil, true)
	kept, _ := s.ReadNote("keep me")
	eq(t, kept != nil, true)
	done, _ = s.Tidy(now + 1000)
	eq(t, done, false, "not again so soon")
}

// Many sessions write at the same moment: nothing may be lost or doubled (test/concurrency.test.js).
func TestEightProcessesWritingAtOnceLoseNothingAndOneWinsAClaimRace(t *testing.T) {
	file := tempDB(t)
	s := openTest(t, file)
	join(t, s, "local_receiver", "Receiver", "r@", NowMS()-1000)
	s.Close()

	const writers, each = 8, 40
	type result struct {
		Sent    int  `json:"sent"`
		Claimed bool `json:"claimed"`
	}
	results := make([]result, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), "BRIDGE_TEST_WRITER=1", "BRIDGE_TEST_FILE="+file,
				fmt.Sprintf("BRIDGE_TEST_COUNT=%d", each), fmt.Sprintf("BRIDGE_TEST_INDEX=%d", i))
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				errs[i] = fmt.Errorf("writer %d: %v %s", i, err, stderr.String())
				return
			}
			errs[i] = json.Unmarshal(out, &results[i])
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		mustOK(t, err)
	}
	sent, claimed := 0, 0
	for _, r := range results {
		sent += r.Sent
		if r.Claimed {
			claimed++
		}
	}
	eq(t, sent, writers*each)
	eq(t, claimed, 1, "one claim wins, the others are refused")

	check := openTest(t, file)
	defer check.Close()
	inbox, err := check.Unread("local_receiver")
	mustOK(t, err)
	eq(t, len(inbox), writers*each, "every message arrived")
	seen := map[string]bool{}
	for _, m := range inbox {
		seen[m.Body] = true
	}
	eq(t, len(seen), writers*each, "no message doubled")
	for i := 0; i < writers; i++ {
		var mine, want []string
		for _, m := range inbox {
			if m.FromKey == fmt.Sprintf("local_writer-%d", i) {
				mine = append(mine, m.Body)
			}
		}
		for k := 0; k < each; k++ {
			want = append(want, fmt.Sprintf("message %d from writer %d", k, i))
		}
		eq(t, mine, want, fmt.Sprintf("writer %d's messages keep their order", i))
	}
	log, err := check.ReadNote("log")
	mustOK(t, err)
	eq(t, log.Version, int64(writers*each), "every append counted")
	eq(t, len(strings.Split(log.Body, "\n")), writers*each, "every appended line kept")
}

func TestAnExpiredClaimIsNotHandedOverAsHeldAndClaimsOfADeadSessionGo(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", t0)
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	main, _ := fakeRepoWithWorktree(t)
	short := mustRes(t)(PathResource("src/short.js", main))
	long := mustRes(t)(PathResource("src/long.js", main))
	_, err := s.Claim(a, []Resource{short}, "", 1, t0)
	mustOK(t, err)
	_, err = s.Claim(a, []Resource{long}, "", 0, t0)
	mustOK(t, err)
	id, err := s.CreateHandoff(HandoffInput{From: a, Title: "Work", Body: "Next: x"}, t0)
	mustOK(t, err)
	later := t0 + 2*60_000 // the one-minute claim has run out
	r, err := s.TakeHandoff(id, b, later)
	mustOK(t, err)
	eq(t, resourceLabels(r.Moved), []string{long.Label})
	eq(t, resourceLabels(r.Claimed), []string{short.Label}, "claimed afresh, with no end")
	mine, _ := s.ClaimsOf(b.Key, later+120_000)
	eq(t, claimLabels(mine), []string{long.Label, short.Label})

	day := int64(24 * 3600_000)
	c := join(t, s, "local_c", "Gamma", "gamma@", t0-3*day) // crashed three days ago, still holding a file
	_, err = s.Claim(c, []Resource{mustRes(t)(PathResource("src/old.js", main))}, "", 0, t0-3*day)
	mustOK(t, err)
	done, err := s.Tidy(t0)
	mustOK(t, err)
	eq(t, done, true)
	theirs, _ := s.QueryStrings("SELECT resource FROM claims WHERE owner_key = 'local_c'")
	eq(t, len(theirs), 0, "a session not seen for days keeps no claims")
	still, _ := s.QueryStrings("SELECT resource FROM claims WHERE owner_key = 'local_b'")
	eq(t, len(still), 2)
}

// A terminal session's /clear gives it a new key: its claims, its messages
// (read or not), its open handoffs and its status line come along.
func TestASessionUnderANewKeyKeepsItsClaimsMessagesHandoffsAndStatus(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	t0 := NowMS()
	b := join(t, s, "local_b", "Beta", "beta@", t0)
	everyone, _ := s.Send(b, nil, "to everyone", true, 0, t0)
	alpha, err := NewBridge(Env{"CLAUDE_CONFIG_DIR": t.TempDir(), "CLAUDE_CODE_ENTRYPOINT": "cli", "CLAUDE_BRIDGE_SESSION": "before-clear"}, 1, s, "mcp")
	mustOK(t, err)
	mustOK(t, s.tx(func() error { // it joined before that message
		_, err := s.exec("UPDATE sessions SET first_seen = ? WHERE key = 'before-clear'", t0-1000)
		return err
	}))
	before, _ := s.Session("before-clear")
	_, err = s.Claim(before, []Resource{mustRes(t)(TaskResource("deploy"))}, "", 0, t0)
	mustOK(t, err)
	_, err = s.SetStatus(before.Key, "deploying the site", t0)
	mustOK(t, err)
	waiting, _ := s.Send(b, before, "still there?", true, 0, t0)
	seen, _ := s.Send(b, before, "seen already", true, 0, t0)
	mustOK(t, s.MarkRead(before.Key, []int64{seen}, t0))
	h, err := s.CreateHandoff(HandoffInput{From: before, Title: "Next steps", Body: "Next: x"}, t0)
	mustOK(t, err)

	alpha.env["CLAUDE_BRIDGE_SESSION"] = "after-clear"
	mustOK(t, alpha.Heartbeat())
	eq(t, alpha.Self.Key, "after-clear")
	now := NowMS()
	mine, _ := s.ClaimsOf("after-clear", now)
	eq(t, claimLabels(mine), []string{"deploy"}, "its claims")
	unread, _ := s.Unread("after-clear")
	var ids []int64
	for _, m := range unread {
		ids = append(ids, m.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	eq(t, ids, []int64{everyone, waiting}, "what it had not read, and nothing it had")
	open, _ := s.ListHandoffs(false)
	eq(t, []any{len(open), open[0].ID, open[0].FromKey}, []any{1, h, "after-clear"}, "its handoff")
	after, _ := s.Session("after-clear")
	eq(t, after.Status, "deploying the site")
	gone, _ := s.Session("before-clear")
	eq(t, gone.ClosedAt > 0, true, "the old key is closed")
	left, _ := s.QueryStrings("SELECT count(*) FROM receipts WHERE session_key = 'before-clear'")
	eq(t, left, []string{"0"})
}

// A whole number is a whole number: no text, fraction or huge value read as one.
func TestNumbersOfMessagesNotesAndHandoffsMustBeWholeNumbers(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	a := join(t, s, "local_a1", "Alpha", "alpha@", 0)
	join(t, s, "local_b2", "Beta", "beta@", 0)
	alpha := &Bridge{env: Env{}, Store: s, via: "mcp", Self: inputOf(a)}
	for _, c := range []struct {
		tool string
		args map[string]any
		name string
	}{
		{"send_message", map[string]any{"to": "b2", "text": "hi", "reply_to": "abc"}, "reply_to"},
		{"send_message", map[string]any{"to": "b2", "text": "hi", "reply_to": 1e300}, "reply_to"},
		{"write_note", map[string]any{"name": "plan", "text": "x", "if_version": 1.5}, "if_version"},
		{"take_handoff", map[string]any{"id": "-1e19"}, "id"},
		{"cancel_handoff", map[string]any{"id": "two"}, "id"},
	} {
		r := alpha.Call(c.tool, c.args)
		eq(t, r.IsError, true, c.tool)
		eq(t, r.Content[0]["text"], `"`+c.name+`" is a whole number.`, c.tool)
	}
	eq(t, alpha.Call("send_message", map[string]any{"to": "b2", "text": "hi", "reply_to": "7"}).IsError, false, "a number written as text")
}

func TestANameWithBracketsIsFoundWholeAndSessionsSharingAnIDAreToldApart(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	join(t, s, "local_1a2b3c4d-1111", "Fix [ui]", "", 0)
	join(t, s, "local_abc999aa-2222", "Other work", "", 0)
	now := NowMS()
	hit, err := s.Resolve("fix [UI]", now)
	mustOK(t, err)
	eq(t, hit.Key, "local_1a2b3c4d-1111", "the whole name")
	hit, err = s.Resolve("Whatever it was called [abc999]", now)
	mustOK(t, err)
	eq(t, hit.Key, "local_abc999aa-2222", "a name as who writes it: its [id]")

	// Two Codex threads from before 0.5.0 with the same start of their id as [id].
	for _, id := range []string{"019b2f00-aaaa-7000-8000-000000000001", "019b2f00-aaaa-7000-8000-000000000002"} {
		join(t, s, id, "Codex work", "codex", 0, func(in *SessionInput) { in.Short, in.Entrypoint = "019b2f", CodexEntrypoint })
	}
	_, err = s.Resolve("Codex work", now)
	mustFail(t, err, `^"Codex work" matches several sessions: Codex work \[019b2f\] \(key 019b2f00-aaaa-7000-8000-00000000000[12]\); Codex work \[019b2f\] \(key 019b2f00-aaaa-7000-8000-00000000000[12]\)\. Use the \[id\], or the key where two share an \[id\]\.$`)
	done, err := s.Tidy(now)
	mustOK(t, err)
	eq(t, done, true)
	shorts, _ := s.QueryStrings("SELECT short FROM sessions WHERE entrypoint = 'codex' ORDER BY key")
	eq(t, shorts, []string{"000001", "000002"}, "the housekeeping gives them the end of their id")
	_, err = s.UpsertSession(SessionInput{Key: "019b2f00-aaaa-7000-8000-000000000003", Short: "019b2f", Entrypoint: CodexEntrypoint}, now)
	mustOK(t, err)
	_, err = s.UpsertSession(SessionInput{Key: "019b2f00-aaaa-7000-8000-000000000003", Short: codexShort("019b2f00-aaaa-7000-8000-000000000003"), Entrypoint: CodexEntrypoint}, now)
	mustOK(t, err)
	row, _ := s.Session("019b2f00-aaaa-7000-8000-000000000003")
	eq(t, row.Short, "000003", "a thread met again gets its [id] at once")
}

// A note deleted and written again goes on from its last version, so the
// version a session read earlier never matches a different text.
func TestANoteWrittenAgainAfterADeleteKeepsCounting(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	now := NowMS()
	for _, text := range []string{"one", "two"} {
		_, err := s.WriteNote(NoteWrite{Name: "Plan", Text: text, By: "Alpha"}, now)
		mustOK(t, err)
	}
	_, err := s.WriteNote(NoteWrite{Name: "plan", Mode: "delete", By: "Alpha"}, now)
	mustOK(t, err)
	two := int64(2)
	_, err = s.WriteNote(NoteWrite{Name: "PLAN", Text: "stale write", IfVersion: &two, By: "Beta"}, now)
	mustFail(t, err, "version 0, not 2")
	again, err := s.WriteNote(NoteWrite{Name: "Plan", Text: "three", By: "Alpha"}, now)
	mustOK(t, err)
	eq(t, again.Version, int64(3))
	left, _ := s.QueryStrings("SELECT count(*) FROM meta WHERE key LIKE 'note_deleted:%'")
	eq(t, left, []string{"0"}, "nothing left behind")
}

func TestTheHousekeepingDropsReadMarksOfSessionsThatAreGone(t *testing.T) {
	s := openTest(t, tempDB(t))
	defer s.Close()
	now := NowMS()
	a := join(t, s, "local_a", "Alpha", "alpha@", now)
	b := join(t, s, "local_b", "Beta", "beta@", now)
	id, _ := s.Send(a, b, "hi", true, 0, now)
	mustOK(t, s.MarkRead(b.Key, []int64{id}, now))
	mustOK(t, s.tx(func() error {
		_, err := s.exec("DELETE FROM sessions WHERE key = 'local_b'")
		return err
	}))
	_, err := s.Tidy(now)
	mustOK(t, err)
	left, _ := s.QueryStrings("SELECT count(*) FROM receipts")
	eq(t, left, []string{"0"})
}
