package e2e

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	testkit "github.com/go-while/nntp-testkit"
	"github.com/go-while/nntp-testkit/client"
	"github.com/go-while/nntp-testkit/fakeserver"
	"github.com/go-while/nntp-testkit/proc"
)

// A dead secondary upstream must not make every client re-download the
// healthy server's active list. In the short-limit build, also prove that
// the retry actually happens after the shortened retry interval.
func TestIncompleteActiveRetry(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	_, port, err := net.SplitHostPort(testkit.DeadAddr(t, "127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	e.Extra = "Timeouts 300 3600"
	e.ExtraServers = fmt.Sprintf(`  Server 127.0.0.1 %s {
    Read test.dead.*
    PostTo test.dead.*
    Retries 0
    ConnectTimeout 1
  }`, port)
	c := e.session()
	list := func() {
		t.Helper()
		if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE: %q", line)
		}
		if lines := c.ReadDotLines(); !containsPrefix(lines, "test.alpha ") {
			t.Fatalf("LIST ACTIVE missing healthy server's group: %q", lines)
		}
	}
	activeRequests := func() int {
		n := 0
		for _, line := range e.Upstream.Lines() {
			if strings.HasPrefix(strings.ToLower(line), "list active") {
				n++
			}
		}
		return n
	}
	list()
	initial := activeRequests()
	if initial == 0 {
		t.Fatal("healthy upstream was not asked for LIST ACTIVE")
	}
	list()
	if got := activeRequests(); got != initial {
		t.Fatalf("healthy upstream refetched immediately: %d then %d", initial, got)
	}
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") == "1" {
		time.Sleep(2300 * time.Millisecond)
		list()
		if got := activeRequests(); got <= initial {
			t.Fatalf("incomplete active list was not retried: %d then %d", initial, got)
		}
	}
}

// TestListActiveRefusedFreshCache: the news server refuses LIST ACTIVE
// and the cache has no active list yet. LIST ACTIVE, LIST ACTIVE.TIMES and
// NEWGROUPS answer 403 (temporary, try again later); they answered 215 and
// an empty list, as if the server had no groups. Within
// ACTIVE_RETRY_SECONDS (60) neither this session nor another one asks the
// server again, and GROUP still works. In the short-limit build (2
// seconds, too short to check the first part on a busy host) the list is
// fetched once that time is over.
func TestListActiveRefusedFreshCache(t *testing.T) {
	short := os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") == "1"
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	// NewsCache asks "list active <Read pattern>" first, then "list active"
	refuse := []string{"502 Permission denied"}
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		OverrideLine: map[string][]string{"LIST active *": refuse, "LIST active": refuse},
	}})
	asked := func() int {
		n := 0
		for _, l := range e.Upstream.Lines() {
			if strings.HasPrefix(strings.ToUpper(l), "LIST ACTIVE") {
				n++
			}
		}
		return n
	}
	want403 := func(c *client.Conn, cmd string) {
		t.Helper()
		code, line := c.Cmd("%s", cmd)
		// (the reply of this case: other errors answer 403 too)
		if code == 403 && strings.Contains(line, "no active list") {
			return
		}
		if code == 215 || code == 231 {
			t.Fatalf("%s: %q %q, want 403", cmd, line, c.ReadDotLines())
		}
		t.Fatalf("%s: %q, want 403", cmd, line)
	}
	c := e.session()
	want403(c, "LIST ACTIVE")
	first := asked()
	if first == 0 {
		t.Fatal("the news server was not asked for LIST ACTIVE")
	}
	for _, cmd := range []string{"LIST", "LIST ACTIVE test.*", "LIST ACTIVE.TIMES",
		"NEWGROUPS 20000101 000000 GMT"} {
		want403(c, cmd)
	}
	other := e.session()
	want403(other, "LIST ACTIVE")
	if got := asked(); got != first && !short {
		t.Errorf("the news server was asked again within the retry time: %d then %d LIST ACTIVE", first, got)
	}
	if code, line := other.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q, want 211", line)
	}
	c.Cmd("QUIT")
	other.Cmd("QUIT")
	if !short {
		return
	}
	// the news server gives its list now
	upstreamWith(t, e, fakeserver.Options{})
	time.Sleep(2300 * time.Millisecond)
	later := e.session()
	if code, line := later.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE after the retry time: %q, want 215", line)
	}
	if lines := later.ReadDotLines(); !containsPrefix(lines, "test.alpha ") {
		t.Fatalf("LIST ACTIVE after the retry time: %q, want test.alpha", lines)
	}
}

// TestListActiveRefusedOnePattern: with two Read patterns, the news server
// answers the first one's LIST ACTIVE (with no groups) and refuses the
// second one and the plain LIST ACTIVE. It gave no whole list, so on a
// fresh cache LIST ACTIVE answers 403 like a refusal of everything; the
// first reply counted as a complete list and LIST ACTIVE gave an empty 215.
func TestListActiveRefusedOnePattern(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.ServerLines = "    Read test.empty.*,test.alpha"
	refuse := []string{"502 Permission denied"}
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		OverrideLine: map[string][]string{"LIST active test.alpha": refuse, "LIST active": refuse},
	}})
	c := e.session()
	code, line := c.Cmd("LIST ACTIVE")
	if code == 215 {
		t.Fatalf("LIST ACTIVE: %q %q, want 403", line, c.ReadDotLines())
	}
	if code != 403 || !strings.Contains(line, "no active list") {
		t.Fatalf("LIST ACTIVE: %q, want 403 ... no active list", line)
	}
	sent := strings.Join(e.Upstream.Lines(), "\n")
	for _, want := range []string{"list active test.empty.*", "list active test.alpha"} {
		if !strings.Contains(strings.ToLower(sent), want) {
			t.Errorf("the news server never got %q; it got:\n%s", want, sent)
		}
	}
	c.Cmd("QUIT")
}

// TestLongGroupName: the upstream offers a group whose name is longer than
// NewsCache's limit (511 characters). GROUP for it is refused with 411, the
// session goes on, and the other groups are still listed.
func TestLongGroupName(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	parts := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		parts = append(parts, strings.Repeat(string(rune('a'+i)), 200))
	}
	long := strings.Join(parts, ".")
	e.Store.AddGroup(long, "a group with a 602-character name")
	e.Store.AddArticle(long, groupArticle(long, 1, []string{"body"}))

	c := e.session()
	if code, line := c.Cmd("GROUP %s", long); code != 411 {
		t.Errorf("GROUP <%d characters>: %.70q, want 411", len(long), line)
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Fatalf("DATE after GROUP <long>: %q", line)
	}
	code, line := c.Cmd("LIST")
	if code != 215 {
		t.Fatalf("LIST: %q", line)
	}
	if lines := c.ReadDotLines(); !containsPrefix(lines, "test.alpha ") {
		t.Errorf("LIST lacks test.alpha when the upstream also has a group with a long name (%d lines)", len(lines))
	}
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Errorf("GROUP test.alpha: %q", line)
	}
}

// TestActiveNameControls: the upstream's active list has rows whose group
// name holds ESC, DEL or a \v, between two good groups. The ESC and DEL
// names went to the clients of LIST ACTIVE as they came (ESC acts on a
// terminal), and the name cut at the \v was test.alpha, which got that
// row's numbers. Now these rows are left out and the good ones are listed
// as before. A bad name already in the active database (stored here by
// GROUP, which stores the name it was asked for, as the active list of an
// older version stored them) isn't listed by LIST ACTIVE, LIST
// ACTIVE.TIMES or NEWGROUPS either.
func TestActiveNameControls(t *testing.T) {
	const (
		esc   = "test.esc\x1b[2Jname"
		del   = "test.del\x7fname"
		alias = "test.alpha\v9"
	)
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.addArticles("test.zulu", 1)
	for _, g := range []string{esc, del, alias} {
		e.Store.AddGroup(g, "")
	}
	want := []string{"test.alpha 1 1 y", "test.zulu 1 1 y"}
	since := time.Unix(time.Now().Unix()-2, 0).UTC().Format("20060102 150405")
	c := e.session()
	// (the lists come in the database's hash order)
	same := func(got, want []string) bool {
		got = append([]string(nil), got...)
		sort.Strings(got)
		return strings.Join(got, "\n") == strings.Join(want, "\n")
	}
	listActive := func(when string) {
		t.Helper()
		if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE %s: %q, want 215", when, line)
		}
		if got := c.ReadDotLines(); !same(got, want) {
			t.Fatalf("LIST ACTIVE %s: %q, want %q", when, got, want)
		}
		// still in step after the list
		if code, line := c.Cmd("DATE"); code != 111 {
			t.Fatalf("DATE after LIST ACTIVE %s: %q, want 111", when, line)
		}
	}
	listActive("from the news server's list")

	for _, g := range []string{esc, del} {
		if code, line := c.Cmd("GROUP %s", g); code != 211 {
			t.Fatalf("GROUP %q: %q, want 211 (the record is stored by it)", g, line)
		}
	}
	listActive("with the bad names stored")
	if code, line := c.Cmd("LIST ACTIVE.TIMES"); code != 215 {
		t.Fatalf("LIST ACTIVE.TIMES: %q, want 215", line)
	}
	var names []string
	for _, l := range c.ReadDotLines() {
		names = append(names, strings.SplitN(l, " ", 2)[0])
	}
	if !same(names, []string{"test.alpha", "test.zulu"}) {
		t.Errorf("LIST ACTIVE.TIMES lists %q, want test.alpha and test.zulu", names)
	}
	if code, line := c.Cmd("NEWGROUPS %s GMT", since); code != 231 {
		t.Fatalf("NEWGROUPS: %q, want 231", line)
	}
	if got := c.ReadDotLines(); !same(got, want) {
		t.Errorf("NEWGROUPS: %q, want %q", got, want)
	}
	c.Cmd("QUIT")
}

func containsPrefix(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// LIST ACTIVE.TIMES and NEWGROUPS report the time NewsCache first stored a
// group locally; no upstream ACTIVE.TIMES lookup is used to backdate it.
func TestActiveTimesUseNewsCacheFirstSeenTime(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	c := e.session()
	before := time.Now().Unix()
	if code, line := c.Cmd("LIST ACTIVE test.alpha"); code != 215 {
		t.Fatalf("LIST ACTIVE: %q, want 215", line)
	}
	active := c.ReadDotLines()
	after := time.Now().Unix()
	code, line := c.Cmd("LIST ACTIVE.TIMES test.alpha")
	if code != 215 {
		t.Fatalf("LIST ACTIVE.TIMES: %q, want 215", line)
	}
	times := c.ReadDotLines()
	if len(times) != 1 {
		t.Fatalf("LIST ACTIVE.TIMES: %q, want one group", times)
	}
	fields := strings.Fields(times[0])
	if len(fields) != 3 || fields[0] != "test.alpha" || fields[2] != "news" {
		t.Fatalf("LIST ACTIVE.TIMES line %q, want name time creator", times[0])
	}
	created, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatalf("LIST ACTIVE.TIMES timestamp %q: %v", fields[1], err)
	}
	if created < before-1 || created > after+1 {
		t.Errorf("cached first-seen time %d is outside [%d, %d]", created, before-1, after+1)
	}
	if len(active) != 1 || active[0] != "test.alpha 1 1 y" {
		t.Fatalf("LIST ACTIVE: %q, want test.alpha 1 1 y", active)
	}
	code, line = c.Cmd("NEWGROUPS %s GMT", time.Unix(before-2, 0).UTC().Format("20060102 150405"))
	if code != 231 {
		t.Fatalf("NEWGROUPS before first sighting: %q, want 231", line)
	}
	if got := c.ReadDotLines(); len(got) != 1 || got[0] != active[0] {
		t.Errorf("NEWGROUPS and LIST ACTIVE disagree: %q vs %q", got, active)
	}
	for _, upstreamLine := range e.Upstream.Lines() {
		if strings.Contains(strings.ToLower(upstreamLine), "active.times") {
			t.Errorf("NewsCache requested upstream creation times: %q", upstreamLine)
		}
	}
}

// TestLongReadPattern: RServer::active copied each element of a server's
// Read list into a 513-byte stack buffer without a length check, at the
// first LIST ACTIVE <wildmat> to the upstream. A Read element of 2000
// characters overwrote the stack (the session aborted).
func TestLongReadPattern(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.ServerLines = "    Read test.*," + strings.Repeat("x", 2000) + ".*"
	c := e.session()
	code, line := c.Cmd("LIST")
	if code != 215 {
		t.Fatalf("LIST with a Read element of 2000 characters: %q", line)
	}
	if lines := c.ReadDotLines(); !containsPrefix(lines, "test.alpha ") {
		t.Errorf("LIST lacks test.alpha (%d lines)", len(lines))
	}
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Errorf("GROUP test.alpha: %q", line)
	}
	want := "list active " + strings.Repeat("x", 2000) + ".*"
	if !containsLine(e.Upstream.Lines(), want) {
		t.Errorf("the upstream didn't get the whole LIST ACTIVE command")
	}
}

// TestActiveListGrowsDuringList: a client reads its LIST ACTIVE slowly
// while another session refreshes the active list and new groups make the
// file grow. The list walked the database without a lock, ran into the
// new records past its mapping and took the sound file for damaged: the
// slow client got part of the list ending in "." as if complete, the file
// was moved to .active64.bad, and NEWGROUPS then listed every group as
// new.
func TestActiveListGrowsDuringList(t *testing.T) {
	const n = 20000
	e := newEnv(t)
	e.Extra += "Timeouts 1 3600\n"
	for i := 0; i < n; i++ {
		e.Store.AddGroup(fmt.Sprintf("test.first.group%05d", i), "g")
	}
	s0 := e.session()
	s0.Deadline = 60 * time.Second
	if code, line := s0.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE: %q", line)
	}
	s0.ReadDotLines()
	s0.Cmd("QUIT")
	// NEWGROUPS has second resolution: the second groups come later
	time.Sleep(2 * time.Second)
	since := time.Now().UTC()
	time.Sleep(1100 * time.Millisecond)

	// A asks for the list and doesn't read it yet
	pa := proc.StartStdio(t, e.procOpts("-i"))
	a := client.New(t, pa.Conn())
	a.Deadline = 60 * time.Second
	if _, err := a.ReadGreeting(); err != nil {
		t.Fatal(err)
	}
	if err := a.Send("LIST ACTIVE\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)

	// B: the list is due again (Timeouts 1); the new groups grow the file
	for i := 0; i < n; i++ {
		e.Store.AddGroup(fmt.Sprintf("test.second.group%05d", i), "g")
	}
	b := e.session()
	b.Deadline = 60 * time.Second
	if code, line := b.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("B: LIST ACTIVE: %q", line)
	}
	if l := b.ReadDotLines(); len(l) != 2*n {
		t.Errorf("B: LIST ACTIVE: %d groups, want %d", len(l), 2*n)
	}
	b.Cmd("QUIT")

	if code, line, err := a.ReadStatus(); code != 215 {
		t.Fatalf("A: LIST ACTIVE: %d %q %v", code, line, err)
	}
	l, err := a.TryReadDotLines()
	if err != nil {
		t.Fatalf("A: LIST ACTIVE: %v after %d groups", err, len(l))
	}
	if len(l) != n {
		t.Errorf("A: LIST ACTIVE: %d groups, want %d (the list before B's refresh)", len(l), n)
	}
	a.Cmd("QUIT")

	if _, err := os.Stat(filepath.Join(e.Spool, ".active64.bad")); err == nil {
		t.Errorf("the sound active database was moved to .active64.bad")
	}
	c := e.session()
	c.Deadline = 60 * time.Second
	code, line := c.Cmd("NEWGROUPS %s GMT", since.Format("20060102 150405"))
	if code != 231 {
		t.Fatalf("NEWGROUPS: %q", line)
	}
	if l := c.ReadDotLines(); len(l) != n || !containsPrefix(l, "test.second.") ||
		containsPrefix(l, "test.first.") {
		t.Errorf("NEWGROUPS since the first list: %d groups, want the %d added later", len(l), n)
	}
	c.Cmd("QUIT")
}

// A GROUP that refreshes the group's numbers from the news server keeps the
// posting flag the active list gave the group (it was set to 'y').
func TestGroupKeepsActiveFlag(t *testing.T) {
	e := newEnv(t)
	e.Extra = "Timeouts 3600 3600"
	var groups atomic.Int32
	upstreamWith(t, e, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
		c.WriteLines("200 fake ready")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			low := strings.ToLower(line)
			switch {
			case strings.HasPrefix(low, "mode"):
				c.WriteLines("200 reader")
			case strings.HasPrefix(low, "list overview.fmt"):
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case strings.HasPrefix(low, "list active"):
				c.WriteLines("215 list", "test.alpha 3 1 m", "test.beta 3 1 n", ".")
			case strings.HasPrefix(low, "group test.alpha"):
				groups.Add(1)
				c.WriteLines("211 4 1 4 test.alpha")
			case strings.HasPrefix(low, "group test.beta"):
				groups.Add(1)
				c.WriteLines("211 4 1 4 test.beta")
			case strings.HasPrefix(low, "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("500 what")
			}
		}
	}})
	s := e.session()
	flags := func() map[string]string {
		t.Helper()
		if code, line := s.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE: %q", line)
		}
		got := map[string]string{}
		for _, l := range s.ReadDotLines() {
			if f := strings.Fields(l); len(f) == 4 {
				got[f[0]] = f[1] + " " + f[3]
			}
		}
		return got
	}
	if got := flags(); got["test.alpha"] != "3 m" || got["test.beta"] != "3 n" {
		t.Fatalf("list from the news server: %v", got)
	}
	// GroupTimeout 0: a GROUP a second later asks the news server
	time.Sleep(1100 * time.Millisecond)
	for _, g := range []string{"test.alpha", "test.beta"} {
		if code, line := s.Cmd("GROUP %s", g); code != 211 {
			t.Fatalf("GROUP %s: %q", g, line)
		}
	}
	if n := groups.Load(); n != 2 {
		t.Fatalf("news server got %d GROUP commands, want 2", n)
	}
	if got := flags(); got["test.alpha"] != "4 m" || got["test.beta"] != "4 n" {
		t.Errorf("after GROUP (new last number, flag kept): %v", got)
	}
}

// postFlagHandler is a news server that greets with greeting, answers
// MODE READER with mode ("" = the greeting's code) and lists one group
// with flag 'y'.
func postFlagHandler(greeting, mode, group string) func(*fakeserver.Conn) {
	if mode == "" {
		mode = greeting[:4] + "reader"
	}
	return func(c *fakeserver.Conn) {
		c.WriteLines(greeting)
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			low := strings.ToLower(line)
			switch {
			case strings.HasPrefix(low, "mode reader"):
				c.WriteLines(mode)
			case low == "list overview.fmt":
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case isListActive(line):
				c.WriteLines("215 list", group+" 3 1 y", ".")
			case low == "quit":
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("500 what")
			}
		}
	}
}

func isListActive(line string) bool {
	low := strings.ToLower(line)
	return low == "list active" || strings.HasPrefix(low, "list active ")
}

// countListActive counts the LIST ACTIVE commands a news server got.
func countListActive(s *fakeserver.Server) int {
	n := 0
	for _, l := range s.Lines() {
		if isListActive(l) {
			n++
		}
	}
	return n
}

// postFlagList runs updatenews -a first unless via is "session", then
// returns a fresh session's LIST ACTIVE as a map from group to flag.
func postFlagList(t *testing.T, e *env, via string) map[string]string {
	t.Helper()
	if via != "session" {
		e.writeConf()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, updatenewsBin(t, e), "-c", e.Conf, "-a")
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("updatenews -a: %v\n%s", err, out)
		}
	}
	p, s := e.sessionProcess()
	if code, line := s.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE: %q", line)
	}
	lines := s.ReadDotLines()
	quitSession(t, p, s)
	flags := map[string]string{}
	for _, l := range lines {
		if f := strings.Fields(l); len(f) != 4 {
			t.Errorf("LIST ACTIVE line %q", l)
		} else if _, dup := flags[f[0]]; dup {
			t.Errorf("LIST ACTIVE lists %s twice: %q", f[0], lines)
		} else {
			flags[f[0]] = f[3]
		}
	}
	return flags
}

// TestActivePostFlagAfterConnect: with setpostflag (the default), the groups
// of a news server that greets with 201 (no posting) get 'n', also when its
// LIST ACTIVE says 'y'. The flags for the list were decided before
// connect(), which is where a 201 turns posting off: a fresh process
// (updatenews -a, a session's first LIST ACTIVE) stored the list's 'y'. A
// 200 server and not-setpostflag keep the list's flag (guards). The reply
// to MODE READER replaces the greeting (RFC 3977 5.3): 201 then 200 allows
// posting (guard), 200 then 201 doesn't. With two servers each gets its
// own flag, in either order. Each case checks that the upstream got one LIST ACTIVE: the
// session served the list updatenews stored (so updatenews decided the
// flag), or fetched it itself.
func TestActivePostFlagAfterConnect(t *testing.T) {
	const no, yes = "201 fake ready, no posting", "200 fake ready"
	for _, tc := range []struct {
		name     string
		greeting string
		mode     string // reply to MODE READER; "" = the greeting's code
		options  string
		want     string
	}{
		{"greeting 201", no, "", "", "n"},
		{"greeting 200", yes, "", "", "y"},
		{"greeting 201, not-setpostflag", no, "", "not-setpostflag", "y"},
		{"greeting 201, mode reader 200", no, "200 reader", "", "y"},
		{"greeting 200, mode reader 201", yes, "201 reader", "", "n"},
	} {
		for _, via := range []string{"session", "updatenews -a"} {
			t.Run(tc.name+", "+via, func(t *testing.T) {
				e := newEnv(t)
				// the list fetched once stays fresh for the session
				e.Extra = "Timeouts 3600 3600"
				e.ServerOptions = tc.options
				upstreamWith(t, e, fakeserver.Options{NoGreeting: true,
					Handler: postFlagHandler(tc.greeting, tc.mode, "test.alpha")})
				flags := postFlagList(t, e, via)
				if len(flags) != 1 || flags["test.alpha"] != tc.want {
					t.Errorf("LIST ACTIVE flags %v, want test.alpha %s", flags, tc.want)
				}
				if n := countListActive(e.Upstream); n != 1 {
					t.Errorf("news server got %d LIST ACTIVE commands, want 1", n)
				}
			})
		}
	}
	// Two servers, in both orders: each must get the flag of its own
	// greeting, and a 201 server's 'n' must not reach the other one.
	for _, order := range []struct {
		name                string
		first, second       string // greetings
		wantAlpha, wantBeta string
	}{
		{"200 then 201", yes, no, "y", "n"},
		{"201 then 200", no, yes, "n", "y"},
	} {
		for _, via := range []string{"session", "updatenews -a"} {
			t.Run("two servers, "+order.name+", "+via, func(t *testing.T) {
				e := newEnv(t)
				e.Extra = "Timeouts 3600 3600"
				e.ServerLines = "    Read test.*"
				upstreamWith(t, e, fakeserver.Options{NoGreeting: true,
					Handler: postFlagHandler(order.first, "", "test.alpha")})
				second := fakeserver.New(t, fakeserver.Options{NoGreeting: true,
					Handler: postFlagHandler(order.second, "", "other.beta")})
				e.ExtraServers = serverBlock(second, "other.*")
				flags := postFlagList(t, e, via)
				if len(flags) != 2 || flags["test.alpha"] != order.wantAlpha || flags["other.beta"] != order.wantBeta {
					t.Errorf("LIST ACTIVE flags %v, want test.alpha %s, other.beta %s", flags, order.wantAlpha, order.wantBeta)
				}
				for _, s := range []*fakeserver.Server{e.Upstream, second} {
					if n := countListActive(s); n != 1 {
						t.Errorf("news server %d got %d LIST ACTIVE commands, want 1", s.Port(), n)
					}
				}
			})
		}
	}
}

// TestActivePostFlagAfterLogin: a news server whose greeting says 201
// (no posting for the host) and whose account may post after the login,
// with User and Password set. The greeting decided, so with setpostflag
// (the default) its groups were all stored read-only ('n'), and a reader
// hid posting. Now CAPABILITIES after the login decides: POST listed
// gives the list's 'y', none gives 'n' also after a 200 greeting; a
// server without CAPABILITIES (500) keeps the greeting's word.
func TestActivePostFlagAfterLogin(t *testing.T) {
	const no, yes = "201 fake ready, no posting", "200 fake ready"
	for _, tc := range []struct {
		name     string
		greeting string
		caps     []string // after the login; nil: 500
		want     string
	}{
		{"201, login allows posting", no, []string{"101 caps", "VERSION 2", "READER", "POST", "."}, "y"},
		{"200, login takes posting away", yes, []string{"101 caps", "VERSION 2", "READER", "."}, "n"},
		{"201, no CAPABILITIES", no, nil, "n"},
		{"200, no CAPABILITIES", yes, nil, "y"},
	} {
		for _, via := range []string{"session", "updatenews -a"} {
			t.Run(tc.name+", "+via, func(t *testing.T) {
				e := newEnv(t)
				e.Extra = "Timeouts 3600 3600"
				e.ServerLines = "    User tester\n    Password secret"
				upstreamWith(t, e, fakeserver.Options{NoGreeting: true,
					Handler: postFlagLoginHandler(tc.greeting, tc.caps)})
				flags := postFlagList(t, e, via)
				if len(flags) != 1 || flags["test.alpha"] != tc.want {
					t.Errorf("LIST ACTIVE flags %v, want test.alpha %s", flags, tc.want)
				}
			})
		}
	}
}

// postFlagLoginHandler: greeting, then MODE READER with the greeting's
// code, AUTHINFO for tester/secret, and caps for CAPABILITIES after the
// login (nil: 500); test.alpha's flag in LIST ACTIVE is 'y'.
func postFlagLoginHandler(greeting string, caps []string) func(*fakeserver.Conn) {
	return func(c *fakeserver.Conn) {
		c.WriteLines(greeting)
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			low := strings.ToLower(line)
			switch {
			case low == "mode reader":
				c.WriteLines(greeting[:4] + "reader")
			case low == "authinfo user tester":
				c.WriteLines("381 password required")
			case low == "authinfo pass secret":
				c.WriteLines("281 authentication accepted")
			case low == "capabilities" && caps != nil:
				c.WriteLines(caps...)
			case low == "list overview.fmt":
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case isListActive(line):
				c.WriteLines("215 list", "test.alpha 3 1 y", ".")
			case low == "quit":
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("500 what")
			}
		}
	}
}

// TestActiveListKeepsNewerGroupNumbers: a LIST ACTIVE that is still being
// read when another session's GROUP stores newer numbers doesn't put the
// list's older ones back. It did: the group's last number went back for
// GroupTimeout (150, then 100), and the next GROUP threw away the
// overview records above 100 that the other session had cached.
func TestActiveListKeepsNewerGroupNumbers(t *testing.T) {
	const group = "test.alpha"
	e := newEnv(t)
	e.GroupTimeout = 60
	var lists, overs atomic.Int32
	release := make(chan struct{})
	upstreamWith(t, e, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
		c.WriteLines("200 fake ready")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			low := strings.ToLower(line)
			f := strings.Fields(low)
			switch {
			case strings.HasPrefix(low, "mode"):
				c.WriteLines("200 reader")
			case strings.HasPrefix(low, "list overview.fmt"):
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case strings.HasPrefix(low, "list active"):
				// the list as it was when asked for; the rest of
				// the reply comes when the test says so
				c.WriteLines("215 list", group+" 100 1 y")
				if lists.Add(1) == 1 {
					<-release
				}
				c.WriteLines(".")
			case strings.HasPrefix(low, "group "+group):
				c.WriteLines("211 150 1 150 " + group)
			case (f[0] == "over" || f[0] == "xover") && len(f) == 2:
				overs.Add(1)
				from, to := 1, 150
				if r := strings.SplitN(f[1], "-", 2); len(r) == 2 {
					from, _ = strconv.Atoi(r[0])
					if r[1] != "" {
						to, _ = strconv.Atoi(r[1])
					}
				}
				out := []string{"224 overview"}
				for n := max(from, 1); n <= min(to, 150); n++ {
					out = append(out, fmt.Sprintf("%d\tsubject %d\ta@b.test\tMon, 2 Nov 2026 10:00:00 +0000\t<%d.%s@fake>\t\t100\t1", n, n, n, group))
				}
				c.WriteLines(append(out, ".")...)
			case strings.HasPrefix(low, "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("500 what")
			}
		}
	}})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	// A asks for the list; its reply stops after the group's line.
	a := e.session()
	a.Deadline = 60 * time.Second
	if err := a.Send("LIST ACTIVE\r\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the news server receives LIST ACTIVE", func() bool { return lists.Load() == 1 })
	// B's GROUP is asked for in a later second than the list.
	time.Sleep(1100 * time.Millisecond)

	b := e.session()
	if code, line := b.Cmd("GROUP %s", group); code != 211 || !strings.HasPrefix(line, "211 150 1 150 ") {
		t.Fatalf("B: GROUP: %q", line)
	}
	if code, line := b.Cmd("XOVER 101-150"); code != 224 {
		t.Fatalf("B: XOVER 101-150: %q", line)
	}
	if got := b.ReadDotLines(); len(got) != 50 {
		t.Fatalf("B: XOVER 101-150: %d records, want 50", len(got))
	}
	b.Cmd("QUIT")
	fetched := overs.Load()
	if fetched == 0 {
		t.Fatalf("B's XOVER sent no OVER upstream")
	}

	released = true
	close(release)
	if code, line, err := a.ReadStatus(); code != 215 {
		t.Fatalf("A: LIST ACTIVE: %d %q %v", code, line, err)
	}
	if l, err := a.TryReadDotLines(); err != nil {
		t.Fatalf("A: LIST ACTIVE: %v", err)
	} else {
		t.Logf("A: LIST ACTIVE: %q", l)
	}
	a.Cmd("QUIT")

	c := e.session()
	if code, line := c.Cmd("GROUP %s", group); code != 211 || !strings.HasPrefix(line, "211 150 1 150 ") {
		t.Errorf("C: GROUP after the list: %q, want 211 150 1 150 (B's newer numbers)", line)
	}
	if code, line := c.Cmd("XOVER 101-150"); code != 224 {
		t.Errorf("C: XOVER 101-150: %q", line)
	} else if got := c.ReadDotLines(); len(got) != 50 {
		t.Errorf("C: XOVER 101-150: %d records, want 50", len(got))
	}
	if n := overs.Load(); n != fetched {
		t.Errorf("C's XOVER sent %d OVER upstream, want 0 (B cached the records)", n-fetched)
	}
	c.Cmd("QUIT")
}

// TestActiveStampFromFuture: the active list's time stamp lies in the
// future after the clock was put back (a VM whose clock was ahead until NTP
// corrected it). The list counted as fresh until the clock got there, and a
// refresh couldn't lower the stamp: new groups stayed invisible for as long
// as the clock had been ahead. A stamp still to come is stale now, and the
// refresh replaces it. (#328 did this for single groups.)
func TestActiveStampFromFuture(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.Extra = "Timeouts 3600 3600"
	listActive := func() []string {
		t.Helper()
		p, c := e.sessionProcess()
		if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE: %q", line)
		}
		lines := c.ReadDotLines()
		quitSession(t, p, c)
		return lines
	}
	requests := func() int {
		n := 0
		for _, l := range e.Upstream.Lines() {
			if strings.HasPrefix(strings.ToLower(l), "list active") {
				n++
			}
		}
		return n
	}
	listActive()
	first := requests()
	if first == 0 {
		t.Fatal("the news server was not asked for the active list")
	}

	// NVcontainer's header: hlen, version (4 bytes each), size, mtime
	// (unsigned longs in newscache's layout, see nvLayout).
	path := filepath.Join(e.Spool, ".active64")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := nvLayoutOf(b)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	mtime := l.mtimeOff()
	now := uint64(time.Now().Unix())
	if stamp := l.at(b, mtime); stamp+60 < now || stamp > now+60 {
		t.Fatalf("%s: stamp %d at %d is not near now (%d) (%s)", path, stamp, mtime, now, l)
	}
	l.put(b, mtime, now+86400)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}

	e.Store.AddGroup("test.new", "a group added after the first list")
	lines := listActive()
	if got := requests(); got == first {
		t.Fatalf("active list stamped a day ahead was served without asking the news server")
	}
	if !containsPrefix(lines, "test.new ") {
		t.Errorf("LIST ACTIVE after the refresh: no test.new: %q", lines)
	}
	b, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if stamp := l.at(b, mtime); stamp > uint64(time.Now().Unix()) {
		t.Errorf("the refresh left the stamp in the future: %d", stamp)
	}
}

// TestActiveListOtherServersGroups: NewsCache asks each server for "LIST
// ACTIVE <pattern>" per pattern of its Read. The filter for that reply
// started with "*" and compared the other servers' patterns with the
// requested one in a way that lost its place after a partial match: with
// one server for "dk.*,de.alt.binaries.*" and one for "de.*", the reply to
// "LIST ACTIVE de.*" (which rightly has de.alt.binaries.x) put
// de.alt.binaries.x into the active list with the second server's numbers,
// although the group is routed to the first.
func TestActiveListOtherServersGroups(t *testing.T) {
	e := newEnv(t)
	e.Store.AddGroup("dk.test", "on the first server")
	e.ServerLines = "    Read dk.*,de.alt.binaries.*"
	st := fakeserver.NewStore()
	st.AddGroup("de.test", "on the second server")
	st.AddGroup("de.alt.binaries.x", "not routed to the second server")
	second := fakeserver.New(t, fakeserver.Options{Store: st})
	e.ExtraServers = serverBlock(second, "de.*")
	c := e.session()
	if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE: %q", line)
	}
	lines := c.ReadDotLines()
	for _, g := range []string{"dk.test ", "de.test "} {
		if !containsPrefix(lines, g) {
			t.Errorf("LIST ACTIVE: no %s: %q", strings.TrimSpace(g), lines)
		}
	}
	if containsPrefix(lines, "de.alt.binaries.x ") {
		t.Errorf("LIST ACTIVE has de.alt.binaries.x from the server it isn't routed to: %q", lines)
	}
	asked := false
	for _, l := range second.Lines() {
		if strings.EqualFold(l, "list active de.*") {
			asked = true
		}
	}
	if !asked {
		t.Fatalf("second server not asked for LIST ACTIVE de.*: %q", second.Lines())
	}
}

// TestActiveListRouting: the active list keeps each group from the server
// GROUP goes to (the longest Read match, the first server on a tie).
//   - An exclusion in another server's Read: the second server reads
//     de.sub.* but not de.sub.special.*, so de.sub.special.x goes to the
//     first (de.*). A filter that negated the other servers' patterns made
//     "!!de.sub.special.*" of it, which matched nothing, and the group was
//     missing from the list.
//   - Two servers with the same Read: the group goes to the first, and so
//     do its numbers, not the second server's.
func TestActiveListRouting(t *testing.T) {
	t.Run("exclusion in another server's Read", func(t *testing.T) {
		e := newEnv(t)
		e.ServerLines = "    Read de.*"
		e.Store.AddGroup("de.sub.special.x", "routed to the first server")
		st := fakeserver.NewStore()
		st.AddGroup("de.sub.special.x", "excluded from the second server")
		st.AddGroup("de.sub.y", "routed to the second server")
		second := fakeserver.New(t, fakeserver.Options{Store: st})
		e.ExtraServers = serverBlock(second, "de.sub.*,!de.sub.special.*")
		c := e.session()
		if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE: %q", line)
		}
		lines := c.ReadDotLines()
		for _, g := range []string{"de.sub.special.x ", "de.sub.y "} {
			if !containsPrefix(lines, g) {
				t.Errorf("LIST ACTIVE: no %s: %q", strings.TrimSpace(g), lines)
			}
		}
	})
	t.Run("same Read on two servers", func(t *testing.T) {
		e := newEnv(t)
		e.addArticles("test.tie", 1)
		e.ServerLines = "    Read test.*"
		st := fakeserver.NewStore()
		st.AddGroup("test.tie", "the same group on the second server")
		st.AddArticle("test.tie", groupArticle("test.tie", 1, []string{"body"}))
		st.AddArticle("test.tie", groupArticle("test.tie", 2, []string{"body"}))
		second := fakeserver.New(t, fakeserver.Options{Store: st})
		e.ExtraServers = serverBlock(second, "test.*")
		c := e.session()
		if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
			t.Fatalf("LIST ACTIVE: %q", line)
		}
		lines := c.ReadDotLines()
		if !containsPrefix(lines, "test.tie 1 1 ") {
			t.Errorf("LIST ACTIVE: test.tie not with the first server's numbers: %q", lines)
		}
	})
}
