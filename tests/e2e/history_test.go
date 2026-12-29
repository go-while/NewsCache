package e2e

import (
	"crypto/md5"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-while/nntp-testkit/fakeserver"
)

// The spool's history (<spool>/.history): ARTICLE <message-id> and the
// other message-ID commands are served from the spool when it has the
// article. NewsCache used to send every message-ID request upstream.

// historyEnv returns an env with "History on" (it is off by default).
func historyEnv(t *testing.T) *env {
	e := newEnv(t)
	e.Extra += "History on\n"
	return e
}

// TestHistoryOffByDefault: without "History on" NewsCache behaves as
// before: ARTICLE <message-id> goes to the upstream server, and the
// spool gets no .history.
func TestHistoryOffByDefault(t *testing.T) {
	e := newEnv(t)
	ids := e.addArticles("test.alpha", 1)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	c.Cmd("ARTICLE 1")
	c.ReadDotLines()
	before := e.Upstream.Count("ARTICLE")
	if code, line := c.Cmd("ARTICLE %s", ids[0]); code != 220 {
		t.Fatalf("ARTICLE <id>: %q", line)
	}
	c.ReadDotLines()
	if n := e.Upstream.Count("ARTICLE"); n != before+1 {
		t.Errorf("upstream ARTICLE count %d -> %d, want +1 (forwarded)", before, n)
	}
	c.Cmd("QUIT")
	if _, err := os.Stat(filepath.Join(e.Spool, ".history")); err == nil {
		t.Errorf("spool has a .history without \"History on\"")
	}
}

// upstreamByID counts upstream requests whose argument is id.
func upstreamByID(e *env, id string) int {
	n := 0
	for _, l := range e.Upstream.Lines() {
		if f := strings.Fields(l); len(f) == 2 && f[1] == id {
			n++
		}
	}
	return n
}

// TestArticleByMessageIDFromSpool: after ARTICLE 1, the message-ID
// commands find the article in the spool and don't ask upstream.
func TestArticleByMessageIDFromSpool(t *testing.T) {
	e := historyEnv(t)
	ids := e.addArticles("test.alpha", 2)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	c.Cmd("ARTICLE 1")
	c.ReadDotLines()
	before := e.Upstream.Count("ARTICLE")
	for _, tc := range []struct {
		cmd  string
		code int
	}{{"ARTICLE", 220}, {"HEAD", 221}, {"BODY", 222}, {"STAT", 223}} {
		code, line := c.Cmd("%s %s", tc.cmd, ids[0])
		if code != tc.code {
			t.Errorf("%s %s: %q, want %d", tc.cmd, ids[0], line, tc.code)
			continue
		}
		if tc.code != 223 {
			lines := c.ReadDotLines()
			if tc.code != 221 && !containsLine(lines, "body of article 1") {
				t.Errorf("%s %s: wrong article: %q", tc.cmd, ids[0], lines)
			}
		}
	}
	for _, cmd := range []string{"XHDR subject " + ids[0], "HDR subject " + ids[0]} {
		code, line := c.Cmd("%s", cmd)
		if code != 221 && code != 225 {
			t.Errorf("%s: %q", cmd, line)
			continue
		}
		if got := c.ReadDotLines(); len(got) != 1 || !strings.HasSuffix(got[0], "article 1 in test.alpha") {
			t.Errorf("%s: %q", cmd, got)
		}
	}
	if n := e.Upstream.Count("ARTICLE"); n != before {
		t.Errorf("upstream ARTICLE count %d -> %d, want no new request", before, n)
	}
	if n := upstreamByID(e, ids[0]); n != 0 {
		t.Errorf("upstream got %d requests for %s, want 0", n, ids[0])
	}
	if _, err := os.Stat(filepath.Join(e.Spool, ".history")); err != nil {
		t.Errorf("no .history in the spool: %v", err)
	}
}

// TestMessageIDOverviewOnly: an article the spool knows only from its
// overview record is fetched by number (and stored) once; the second
// request is served from the spool.
func TestMessageIDOverviewOnly(t *testing.T) {
	e := historyEnv(t)
	ids := e.addArticles("test.alpha", 3)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	if code, line := c.Cmd("XOVER 1-3"); code != 224 {
		t.Fatalf("XOVER: %q", line)
	}
	c.ReadDotLines()
	for i := 0; i < 2; i++ {
		if code, line := c.Cmd("ARTICLE %s", ids[1]); code != 220 {
			t.Fatalf("ARTICLE %s (%d): %q", ids[1], i+1, line)
		}
		if lines := c.ReadDotLines(); !containsLine(lines, "body of article 2") {
			t.Errorf("ARTICLE %s: wrong article: %q", ids[1], lines)
		}
	}
	if n := upstreamByID(e, ids[1]); n != 0 {
		t.Errorf("upstream got %d requests for %s, want 0", n, ids[1])
	}
	byNumber := 0
	for _, l := range e.Upstream.Lines() {
		if strings.EqualFold(l, "ARTICLE 2") {
			byNumber++
		}
	}
	if byNumber != 1 {
		t.Errorf("upstream got ARTICLE 2 %d times, want once: %q", byNumber, e.Upstream.Lines())
	}
}

// TestMessageIDCrosspost: an article crossposted to two groups and read
// in one is found by message-ID while the other group is selected.
func TestMessageIDCrosspost(t *testing.T) {
	e := historyEnv(t)
	e.addArticles("test.alpha", 1)
	e.addArticles("test.beta", 1)
	id := "<cross@upstream.test>"
	for _, g := range []string{"test.alpha", "test.beta"} {
		e.Store.AddArticle(g, fakeserver.Article{
			Number:    2,
			MessageID: id,
			Headers: []string{
				"From: poster@upstream.test",
				"Subject: crossposted",
				"Newsgroups: test.alpha,test.beta",
				"Xref: upstream.test test.alpha:2 test.beta:2",
			},
			Body: []string{"crossposted body"},
		})
	}
	c := e.session()
	c.Cmd("GROUP test.alpha")
	if code, line := c.Cmd("ARTICLE 2"); code != 220 {
		t.Fatalf("ARTICLE 2 in test.alpha: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("GROUP test.beta")
	before := e.Upstream.Count("ARTICLE")
	if code, line := c.Cmd("ARTICLE %s", id); code != 220 {
		t.Fatalf("ARTICLE %s in test.beta: %q", id, line)
	}
	if lines := c.ReadDotLines(); !containsLine(lines, "crossposted body") {
		t.Errorf("ARTICLE %s: wrong article: %q", id, lines)
	}
	if n := e.Upstream.Count("ARTICLE"); n != before {
		t.Errorf("upstream ARTICLE count %d -> %d, want no new request", before, n)
	}
}

// TestMessageIDCrosspostOffline: a crosspost whose article the spool
// holds in test.alpha and only its overview record in test.beta is served
// by message-ID offline while test.beta is selected (it got 430: only the
// overview's group was tried for the body).
func TestMessageIDCrosspostOffline(t *testing.T) {
	e := historyEnv(t)
	e.addArticles("test.alpha", 1)
	e.addArticles("test.beta", 1)
	id := "<cross-offline@upstream.test>"
	for _, g := range []string{"test.alpha", "test.beta"} {
		e.Store.AddArticle(g, fakeserver.Article{
			Number:    2,
			MessageID: id,
			Headers: []string{
				"From: poster@upstream.test",
				"Subject: crossposted",
				"Newsgroups: test.alpha,test.beta",
				"Xref: upstream.test test.alpha:2 test.beta:2",
			},
			Body: []string{"crossposted body"},
		})
	}
	c := e.session()
	c.Cmd("GROUP test.alpha")
	if code, line := c.Cmd("ARTICLE 2"); code != 220 {
		t.Fatalf("ARTICLE 2 in test.alpha: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("GROUP test.beta")
	if code, line := c.Cmd("OVER 1-2"); code != 224 {
		t.Fatalf("OVER in test.beta: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("QUIT")

	e.ServerOptions = "offline"
	c2 := e.session()
	if code, line := c2.Cmd("GROUP test.beta"); code != 211 {
		t.Fatalf("GROUP test.beta offline: %q", line)
	}
	if code, line := c2.Cmd("ARTICLE %s", id); code != 220 {
		t.Fatalf("ARTICLE %s offline in test.beta: %q", id, line)
	}
	if lines := c2.ReadDotLines(); !containsLine(lines, "crossposted body") {
		t.Errorf("ARTICLE %s: wrong article: %q", id, lines)
	}
}

// TestMessageIDStaleEntry: when the group's database is gone (as after
// newscacheclean removed it), the history's entry is stale; the article
// comes from upstream by message-ID.
func TestMessageIDStaleEntry(t *testing.T) {
	e := historyEnv(t)
	ids := e.addArticles("test.alpha", 1)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	c.Cmd("ARTICLE 1")
	c.ReadDotLines()
	c.Cmd("QUIT")

	if err := os.Remove(filepath.Join(e.Spool, "test", "alpha", ".db")); err != nil {
		t.Fatal(err)
	}
	c2 := e.session()
	if code, line := c2.Cmd("ARTICLE %s", ids[0]); code != 220 {
		t.Fatalf("ARTICLE %s after the database went: %q", ids[0], line)
	}
	if lines := c2.ReadDotLines(); !containsLine(lines, "body of article 1") {
		t.Errorf("wrong article: %q", lines)
	}
	if n := upstreamByID(e, ids[0]); n != 1 {
		t.Errorf("upstream got %d requests for %s, want 1", n, ids[0])
	}
	c2.Cmd("QUIT")
}

// TestHistoryCleanerPrunesStaleEntry checks the live hash records, not bytes
// left in free space. A client lookup would itself remove the stale entry, so
// no client session is opened between removing the database and the cleaner.
func TestHistoryCleanerPrunesStaleEntry(t *testing.T) {
	e := historyEnv(t)
	clean := filepath.Join(filepath.Dir(e.Bin), "newscacheclean")
	if _, err := os.Stat(clean); err != nil {
		t.Skipf("newscacheclean unavailable: %v", err)
	}
	lookup := filepath.Join(filepath.Dir(e.Bin), "..", "NServer-0.9.1", "checks", "cHistory")
	if _, err := os.Stat(lookup); err != nil {
		t.Skipf("history inspection helper unavailable (build checks/cHistory): %v", err)
	}
	stale := e.addArticles("test.stale", 1)[0]
	keep := e.addArticles("test.keep", 1)[0]
	c := e.session()
	for _, group := range []string{"test.stale", "test.keep"} {
		if code, line := c.Cmd("GROUP %s", group); code != 211 {
			t.Fatalf("GROUP %s: %q", group, line)
		}
		if code, line := c.Cmd("ARTICLE 1"); code != 220 {
			t.Fatalf("ARTICLE 1 in %s: %q", group, line)
		}
		c.ReadDotLines()
	}
	if code, line := c.Cmd("QUIT"); code != 205 {
		t.Fatalf("QUIT: %q", line)
	}
	locations := func(id string) string {
		t.Helper()
		out, err := exec.Command(lookup, "--lookup", e.Spool, id).CombinedOutput()
		if err != nil {
			t.Fatalf("history lookup %s: %v\n%s", id, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := locations(stale); got != "test.stale:1" {
		t.Fatalf("history before cleanup: stale ID has %q, want test.stale:1", got)
	}
	if got := locations(keep); got != "test.keep:1" {
		t.Fatalf("history before cleanup: retained ID has %q, want test.keep:1", got)
	}
	if err := os.Remove(filepath.Join(e.Spool, "test", "stale", ".db")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(clean, "-c", e.Conf).CombinedOutput(); err != nil {
		t.Fatalf("newscacheclean: %v\n%s", err, out)
	}
	if got := locations(stale); got != "" {
		t.Errorf("history after cleanup: stale ID still has %q", got)
	}
	if got := locations(keep); got != "test.keep:1" {
		t.Errorf("history after cleanup: retained ID has %q, want test.keep:1", got)
	}
}

func TestHistoryLookupLongPath(t *testing.T) {
	lookup := filepath.Join(filepath.Dir(binPath(t)), "..", "NServer-0.9.1", "checks", "cHistory")
	if _, err := os.Stat(lookup); err != nil {
		t.Skipf("history inspection helper unavailable (build checks/cHistory): %v", err)
	}
	cmd := exec.Command(lookup, "--lookup", strings.Repeat("x", 8192), "<a@b>")
	out, err := cmd.CombinedOutput()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 ||
		!strings.Contains(string(out), "spool path too long") {
		t.Fatalf("overlong history path: %v, %q; want exit 2 and a diagnostic", err, out)
	}
}

// TestMessageIDUpstreamDown: with the upstream gone, an article in the
// spool is still served by message-ID.
func TestMessageIDUpstreamDown(t *testing.T) {
	e := historyEnv(t)
	ids := e.addArticles("test.alpha", 2)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	c.Cmd("ARTICLE 2")
	c.ReadDotLines()
	c.Cmd("QUIT")

	// A reader configured not to cache the group must go upstream. It
	// cannot inspect the on-disk record to discard its history location.
	e.ServerOptions = "not-cached"
	remote := e.session()
	before := upstreamByID(e, ids[1])
	if code, line := remote.Cmd("ARTICLE %s", ids[1]); code != 220 {
		t.Fatalf("ARTICLE %s with caching disabled: %q", ids[1], line)
	}
	remote.ReadDotLines()
	remote.Cmd("QUIT")
	if got := upstreamByID(e, ids[1]); got != before+1 {
		t.Fatalf("requests upstream for %s with caching disabled: %d -> %d, want +1", ids[1], before, got)
	}

	e.ServerOptions = ""
	e.Upstream.Close()
	c2 := e.session()
	if code, line := c2.Cmd("ARTICLE %s", ids[1]); code != 220 {
		t.Fatalf("ARTICLE %s with upstream down: %q", ids[1], line)
	}
	if lines := c2.ReadDotLines(); !containsLine(lines, "body of article 2") {
		t.Errorf("wrong article: %q", lines)
	}
	if code, line := c2.Cmd("STAT %s", ids[1]); code != 223 {
		t.Errorf("STAT %s with upstream down: %q", ids[1], line)
	}
}

// TestMessageIDSpoolReadRights: an article in the spool is not served by
// message-ID to a client whose Read list doesn't allow any of its groups.
func TestMessageIDSpoolReadRights(t *testing.T) {
	e := historyEnv(t)
	e.addArticles("test.alpha", 1)
	secret := e.addArticles("test.secret", 1)
	c := e.session()
	c.Cmd("GROUP test.secret")
	c.Cmd("ARTICLE 1")
	c.ReadDotLines()
	c.Cmd("QUIT")

	e.AccessList = `AccessList {
  Client stdin {
    allow read post
    List *
    Read test.alpha
    PostTo test.alpha
    Authentication none
  }
  Default {
    allow none
  }
}`
	c2 := e.session()
	for _, cmd := range []string{"ARTICLE", "HEAD", "BODY", "STAT"} {
		code, line := c2.Cmd("%s %s", cmd, secret[0])
		if code >= 220 && code <= 222 {
			c2.ReadDotLines()
		}
		if code != 502 {
			t.Errorf("%s %s: %q, want 502", cmd, secret[0], line)
		}
	}
	if code, line := c2.Cmd("XHDR subject %s", secret[0]); code != 502 {
		if code == 221 {
			c2.ReadDotLines()
		}
		t.Errorf("XHDR subject %s: %q, want 502", secret[0], line)
	}
}

// TestMessageIDHistoryRefill: a spool without a history (written by an
// older version, or after .history was removed) gets its entries back as
// clients read its articles.
func TestMessageIDHistoryRefill(t *testing.T) {
	e := historyEnv(t)
	ids := e.addArticles("test.alpha", 1)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	c.Cmd("ARTICLE 1")
	c.ReadDotLines()
	c.Cmd("QUIT")

	if err := os.RemoveAll(filepath.Join(e.Spool, ".history")); err != nil {
		t.Fatal(err)
	}
	c2 := e.session()
	c2.Cmd("GROUP test.alpha")
	if code, line := c2.Cmd("ARTICLE 1"); code != 220 {
		t.Fatalf("ARTICLE 1: %q", line)
	}
	c2.ReadDotLines()
	before := e.Upstream.Count("ARTICLE")
	if code, line := c2.Cmd("ARTICLE %s", ids[0]); code != 220 {
		t.Fatalf("ARTICLE %s: %q", ids[0], line)
	}
	c2.ReadDotLines()
	if n := e.Upstream.Count("ARTICLE"); n != before {
		t.Errorf("upstream ARTICLE count %d -> %d, want the article from the spool", before, n)
	}
}

// A cached read waiting for a history shard must let a different reader
// select and read the same group through a different shard.
func TestHistoryShardWaitAllowsGroupReads(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux /proc/locks to observe the blocked reader")
	}
	if _, err := os.ReadFile("/proc/locks"); err != nil {
		t.Skipf("cannot inspect file locks: %v", err)
	}
	e := historyEnv(t)
	e.GroupTimeout = 86400
	const group = "test.historywait"
	ids := e.addArticles(group, 8)
	shard := func(id string) byte { return md5.Sum([]byte(id))[0] >> 4 }
	other := 1
	for other < len(ids) && shard(ids[other]) == shard(ids[0]) {
		other++
	}
	if other == len(ids) {
		t.Fatal("fixture must put two articles in different history shards")
	}
	p, first := e.sessionProcess()
	if code, line := first.Cmd("GROUP %s", group); code != 211 {
		t.Fatal(line)
	}
	for _, article := range []int{1, other + 1} {
		if code, line := first.Cmd("ARTICLE %d", article); code != 220 {
			t.Fatal(line)
		}
		first.ReadDotLines()
	}
	p2, second := e.sessionProcess()

	path := filepath.Join(e.Spool, ".history", fmt.Sprintf("%x", shard(ids[0])))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Hold both lock families: the server uses POSIX record locks, or
	// BSD flock when built with USE_FLOCK. On Linux they are independent.
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Skipf("cannot hold flock next to the record lock here: %v", err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	inode := ":" + strconv.FormatUint(uint64(st.Sys().(*syscall.Stat_t).Ino), 10)
	holds := func(pid int, blocked bool) bool {
		b, err := os.ReadFile("/proc/locks")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 1 && fields[1] == "->" {
				if !blocked {
					continue
				}
				fields = fields[1:]
			} else if blocked {
				continue
			}
			if len(fields) >= 6 && (fields[1] == "POSIX" || fields[1] == "FLOCK") &&
				fields[4] == strconv.Itoa(pid) && strings.HasSuffix(fields[5], inode) {
				return true
			}
		}
		return false
	}
	if !holds(os.Getpid(), false) {
		t.Skip("the fixture's history lock is not visible in /proc/locks")
	}
	if err := first.Send("ARTICLE 1\r\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !holds(p.Pid(), true) {
		if time.Now().After(deadline) {
			t.Fatal("the first reader did not wait for the held history shard")
		}
		time.Sleep(10 * time.Millisecond)
	}
	second.Deadline = 5 * time.Second
	if code, line, err := second.TryCmd("GROUP %s", group); err != nil || code != 211 {
		t.Fatalf("second reader could not select %s while history was locked: %q, %v", group, line, err)
	}
	if code, line := second.Cmd("ARTICLE %d", other+1); code != 220 {
		t.Fatal(line)
	}
	if body := second.ReadDotLines(); !containsLine(body, "Message-ID: "+ids[other]) {
		t.Fatalf("second reader got %q, want %s", body, ids[other])
	}
	lk.Type = syscall.F_UNLCK
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if code, line, err := first.ReadStatus(); err != nil || code != 220 {
		t.Fatalf("first reader did not resume after the shard was unlocked: %q, %v", line, err)
	}
	first.ReadDotLines()
	quitSession(t, p, first)
	quitSession(t, p2, second)
}

// TestHistoryConfig: History takes on/off (yes/no), is off by default,
// and newscache -p prints it.
func TestHistoryConfig(t *testing.T) {
	for _, c := range []struct {
		extra, want string
	}{
		{"", "History off"},
		{"History on", "History on"},
		{"History yes", "History on"},
		{"History off", "History off"},
		{"History no", "History off"},
		{"History maybe", ""},
	} {
		t.Run(c.extra, func(t *testing.T) {
			e := newEnv(t)
			e.Extra = c.extra
			e.writeConf()
			out, err := exec.Command(e.Bin, "-c", e.Conf, "-p").CombinedOutput()
			if c.want == "" {
				if err == nil {
					t.Fatalf("newscache -p accepted %q:\n%s", c.extra, out)
				}
				if !strings.Contains(string(out), "History expects on or off") {
					t.Errorf("%q: error %q", c.extra, strings.TrimSpace(string(out)))
				}
				return
			}
			if err != nil {
				t.Fatalf("newscache -p: %v\n%s", err, out)
			}
			if !strings.Contains("\n"+string(out), "\n"+c.want+"\n") {
				t.Errorf("newscache -p output lacks %q:\n%s", c.want, out)
			}
		})
	}
}

// TestMessageIDXrefSubset: an article crossposted to a group the client
// may read (test.alpha) and one it may not (test.secret), which the
// upstream carries only in test.secret, so Xref names only test.secret.
// STAT <id> decided from Xref (502) while ARTICLE <id> decided from
// Newsgroups (220); both now follow Newsgroups. And the overview-only
// record in test.secret was fetched by number into that group, which the
// client may not read; now the article is fetched by message-ID.
func TestMessageIDXrefSubset(t *testing.T) {
	e := historyEnv(t)
	e.addArticles("test.alpha", 1)
	e.Store.AddGroup("test.secret", "secret")
	const id = "<cross.xref@upstream.test>"
	e.Store.AddArticle("test.secret", fakeserver.Article{
		Number:    1,
		MessageID: id,
		Headers: []string{
			"From: poster@upstream.test",
			"Subject: crossposted, carried in test.secret only",
			"Newsgroups: test.alpha,test.secret",
		},
		Body: []string{"crossposted body"},
	})
	// a client that may read everything puts the overview into the spool
	c := e.session()
	c.Cmd("GROUP test.secret")
	if code, line := c.Cmd("XOVER 1-1"); code != 224 {
		t.Fatalf("XOVER: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("QUIT")

	e.AccessList = `AccessList {
  Client stdin {
    allow read post
    List *
    Read test.alpha
    PostTo test.alpha
    Authentication none
  }
  Default {
    allow none
  }
}`
	before := len(e.Upstream.Lines())
	c2 := e.session()
	if code, line := c2.Cmd("STAT %s", id); code != 223 {
		t.Errorf("STAT %s: %q, want 223 (Newsgroups names test.alpha)", id, line)
	}
	if code, line := c2.Cmd("ARTICLE %s", id); code != 220 {
		t.Errorf("ARTICLE %s: %q, want 220", id, line)
	} else if lines := c2.ReadDotLines(); !containsLine(lines, "crossposted body") {
		t.Errorf("ARTICLE %s: %q", id, lines)
	}
	c2.Cmd("QUIT")
	for _, l := range e.Upstream.Lines()[before:] {
		if strings.EqualFold(l, "ARTICLE 1") {
			t.Errorf("upstream got %q: fetched into a group the client may not read", l)
		}
	}
}

// historyFiles returns the history's shard files in the spool.
func historyFiles(t *testing.T, e *env) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(e.Spool, ".history", "[0-9a-f]"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// historyKB is the disk space of the history's shard files in KB, counted
// like newscacheclean does (st_blocks). It can be far below the files'
// sizes: the tables are mostly zeros, which some file systems (ZFS with
// compression, as on the FreeBSD runner) don't store.
func historyKB(t *testing.T, e *env) int64 {
	t.Helper()
	var blocks int64
	for _, f := range historyFiles(t, e) {
		var st syscall.Stat_t
		if err := syscall.Stat(f, &st); err != nil {
			t.Fatal(err)
		}
		blocks += int64(st.Blocks)
	}
	return blocks / 2
}

// TestHistorySpoolSize: newscacheclean didn't count the history in
// SpoolSize, and its files never shrink. It now counts them, removes the
// history when it alone takes more than half of SpoolSize (it is only a
// cache of the spool), and removes a leftover history after History off.
func TestHistorySpoolSize(t *testing.T) {
	clean := func(t *testing.T, e *env) {
		t.Helper()
		bin := filepath.Join(filepath.Dir(e.Bin), "newscacheclean")
		if _, err := os.Stat(bin); err != nil {
			t.Skipf("newscacheclean not found next to %s", e.Bin)
		}
		e.writeConf()
		if out, err := exec.Command(bin, "-c", e.Conf).CombinedOutput(); err != nil {
			t.Fatalf("newscacheclean: %v\n%s", err, out)
		}
	}
	fill := func(t *testing.T, e *env) {
		t.Helper()
		e.addArticles("test.alpha", 64) // spread over the 16 shards
		c := e.session()
		c.Cmd("GROUP test.alpha")
		if code, line := c.Cmd("XOVER 1-64"); code != 224 {
			t.Fatalf("XOVER: %q", line)
		}
		c.ReadDotLines()
		c.Cmd("QUIT")
		if n := len(historyFiles(t, e)); n < 8 {
			t.Fatalf("%d history files after XOVER, want most of 16", n)
		}
	}

	t.Run("empty spool", func(t *testing.T) {
		e := historyEnv(t)
		e.Extra += "SpoolSize 1024\n"
		for i := 0; i < 2; i++ {
			clean(t, e)
			if files := historyFiles(t, e); len(files) != 0 {
				t.Fatalf("cleaning an empty spool created %d history shards", len(files))
			}
		}
	})

	t.Run("within SpoolSize", func(t *testing.T) {
		e := historyEnv(t)
		fill(t, e)
		n := len(historyFiles(t, e))
		clean(t, e)
		if m := len(historyFiles(t, e)); m != n {
			t.Errorf("history files %d -> %d, want kept", n, m)
		}
	})

	t.Run("more than half of SpoolSize", func(t *testing.T) {
		e := historyEnv(t)
		fill(t, e)
		// SpoolSize at the history's own size: it then takes more
		// than half of it, on any file system
		kb := historyKB(t, e)
		if kb < 1 {
			kb = 1
		}
		e.Extra += fmt.Sprintf("SpoolSize %d\n", kb)
		clean(t, e)
		if m := historyFiles(t, e); len(m) != 0 {
			t.Errorf("history files kept: %q", m)
		}
	})

	t.Run("History off", func(t *testing.T) {
		e := historyEnv(t)
		fill(t, e)
		e.Extra = strings.Replace(e.Extra, "History on\n", "", 1)
		clean(t, e)
		if m := historyFiles(t, e); len(m) != 0 {
			t.Errorf("history files kept after History off: %q", m)
		}
	})
}

// TestHistoryRemovedWhileOpen: newscacheclean removes the history while a
// session has it open. The session went on in the removed files, so the
// article it reads from the spool afterwards got no new history entry, and
// an offline session answered 430 for its Message-ID.
func TestHistoryRemovedWhileOpen(t *testing.T) {
	e := historyEnv(t)
	bin := filepath.Join(filepath.Dir(e.Bin), "newscacheclean")
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("newscacheclean not found next to %s", e.Bin)
	}
	e.GroupTimeout = 600
	ids := e.addArticles("test.alpha", 64)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	if code, line := c.Cmd("XOVER 1-64"); code != 224 {
		t.Fatalf("XOVER: %q", line)
	}
	c.ReadDotLines()
	read := func() {
		t.Helper()
		if code, line := c.Cmd("ARTICLE 1"); code != 220 {
			t.Fatalf("ARTICLE 1: %q", line)
		}
		c.ReadDotLines()
	}
	read()
	// just over half of SpoolSize, so that the group itself fits
	kb := historyKB(t, e)
	if kb < 1 {
		kb = 1
	}
	e.Extra += fmt.Sprintf("SpoolSize %d\n", 2*kb-1)
	e.writeConf()
	if out, err := exec.Command(bin, "-c", e.Conf).CombinedOutput(); err != nil {
		t.Fatalf("newscacheclean: %v\n%s", err, out)
	}
	if m := historyFiles(t, e); len(m) != 0 {
		t.Fatalf("history files kept: %q", m)
	}
	fetched := e.Upstream.Count("ARTICLE")
	read()
	if n := e.Upstream.Count("ARTICLE"); n != fetched {
		t.Fatalf("ARTICLE 1 was fetched again, want it from the spool")
	}
	e.ServerOptions = "offline"
	o := e.session()
	if code, line := o.Cmd("ARTICLE %s", ids[0]); code != 220 {
		t.Errorf("ARTICLE %s offline: %q, want 220", ids[0], line)
	} else {
		o.ReadDotLines()
	}
}

// TestMessageIDReadableOverviewOnly: a crosspost with an odd Newsgroups
// header, of which the spool has the overview record in a group the client
// may read and the body only in one it may not read. The read right was
// taken from the group with the body: 502, although ARTICLE by number in
// the readable group works. Without the readable group it stays refused.
func TestMessageIDReadableOverviewOnly(t *testing.T) {
	e := historyEnv(t)
	const id = "<odd.crosspost@upstream.test>"
	for _, g := range []string{"test.alpha", "test.secret"} {
		e.Store.AddGroup(g, g)
		e.Store.AddArticle(g, fakeserver.Article{
			Number:    1,
			MessageID: id,
			Headers: []string{"From: poster@upstream.test", "Subject: odd crosspost", "Message-ID: " + id,
				"Newsgroups: test.alpha,\x07test.secret\x07"},
			Body: []string{"body of the crosspost"},
		})
	}
	c := e.session()
	c.Cmd("GROUP test.secret")
	if code, line := c.Cmd("ARTICLE 1"); code != 220 {
		t.Fatalf("ARTICLE 1 in test.secret: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("GROUP test.alpha")
	wantNumbers(t, "XOVER 1-1 in test.alpha", xover(t, c, 1, 1), 1)
	c.Cmd("QUIT")
	for _, tc := range []struct {
		read string
		code int
	}{{"test.alpha", 220}, {"test.other", 502}} {
		e.AccessList = `AccessList {
  Client stdin {
    allow read
    List *
    Read ` + tc.read + `
    Authentication none
  }
  Default {
    allow none
  }
}`
		c := e.session()
		code, line := c.Cmd("ARTICLE %s", id)
		if code != tc.code {
			t.Errorf("Read %s: ARTICLE %s: %q, want %d", tc.read, id, line, tc.code)
		}
		if code == 220 {
			c.ReadDotLines()
		}
		c.Cmd("QUIT")
	}
}

// TestMessageIDOddNewsgroupsHeader: an article in the spool under a group
// the client may read is served by message-ID even when its Newsgroups
// header can't give the right: a control byte in it, as on a real
// server ("bc.politics,\x07can.politics,\x07..."), or no group the client
// may read. The same article was readable by number. NewsCache answered 502 (live test, 2026-11-20).
// In a group the client may not read, the header still decides. (No case
// without a Newsgroups header: the fake server adds one when it serves
// the article.)
func TestMessageIDOddNewsgroupsHeader(t *testing.T) {
	for _, tc := range []struct {
		name string
		ngs  []string
	}{
		// as in the live test's article: a BEL after each comma
		{"bel", []string{"Newsgroups: test.alpha,\x07test.uncarried\x07"}},
		{"vtab", []string{"Newsgroups: test.alpha,test.uncarried\v"}},
		// a valid header naming no group the restricted client may read
		{"othergroups", []string{"Newsgroups: test.uncarried"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := historyEnv(t)
			e.addArticles("test.other", 1)
			e.Store.AddGroup("test.alpha", "alpha")
			e.Store.AddGroup("test.secret", "secret")
			const id = "<odd.newsgroups@upstream.test>"
			const secretID = "<odd.secret@upstream.test>"
			add := func(group, mid string) {
				h := []string{"From: poster@upstream.test", "Subject: odd Newsgroups header", "Message-ID: " + mid}
				e.Store.AddArticle(group, fakeserver.Article{
					Number:    1,
					MessageID: mid,
					Headers:   append(h, tc.ngs...),
					Body:      []string{"body of the odd article"},
				})
			}
			add("test.alpha", id)
			add("test.secret", secretID)
			// a client that may read everything puts both into the spool
			c := e.session()
			for _, g := range []string{"test.alpha", "test.secret"} {
				c.Cmd("GROUP %s", g)
				if code, line := c.Cmd("ARTICLE 1"); code != 220 {
					t.Fatalf("ARTICLE 1 in %s: %q", g, line)
				}
				c.ReadDotLines()
			}
			c.Cmd("GROUP test.other")
			for _, tc2 := range []struct {
				cmd  string
				code int
			}{{"ARTICLE", 220}, {"HEAD", 221}, {"BODY", 222}} {
				code, line := c.Cmd("%s %s", tc2.cmd, id)
				if code != tc2.code {
					t.Errorf("%s %s from test.other: %q, want %d", tc2.cmd, id, line, tc2.code)
					continue
				}
				c.ReadDotLines()
			}
			for _, tc2 := range []struct {
				cmd  string
				code int
			}{{"XHDR subject " + id, 221}, {"HDR subject " + id, 225}, {"XPAT subject " + id + " *", 221}} {
				code, line := c.Cmd("%s", tc2.cmd)
				if code != tc2.code {
					t.Errorf("%s from test.other: %q, want %d", tc2.cmd, line, tc2.code)
					continue
				}
				if got := c.ReadDotLines(); len(got) != 1 || !strings.Contains(got[0], "odd Newsgroups header") {
					t.Errorf("%s: %q", tc2.cmd, got)
				}
			}
			c.Cmd("QUIT")

			before := upstreamByID(e, id)
			c2 := e.session()
			if code, line := c2.Cmd("ARTICLE %s", id); code != 220 {
				t.Errorf("ARTICLE %s in a new session: %q, want 220", id, line)
			} else if lines := c2.ReadDotLines(); !containsLine(lines, "body of the odd article") {
				t.Errorf("ARTICLE %s: %q", id, lines)
			}
			c2.Cmd("QUIT")
			if n := upstreamByID(e, id); n != before {
				t.Errorf("upstream got %d requests for %s, want the spool's copy", n-before, id)
			}

			// a client that may not read test.secret: the header decides,
			// and it gives no right
			e.AccessList = `AccessList {
  Client stdin {
    allow read
    List *
    Read test.alpha,test.other
    Authentication none
  }
  Default {
    allow none
  }
}`
			c3 := e.session()
			if code, line := c3.Cmd("ARTICLE %s", secretID); code != 502 {
				if code == 220 {
					c3.ReadDotLines()
				}
				t.Errorf("ARTICLE %s (only in test.secret): %q, want 502", secretID, line)
			}
			if code, line := c3.Cmd("ARTICLE %s", id); code != 220 {
				t.Errorf("ARTICLE %s (in test.alpha) with Read test.alpha: %q, want 220", id, line)
			} else {
				c3.ReadDotLines()
			}
			c3.Cmd("QUIT")
		})
	}
}
