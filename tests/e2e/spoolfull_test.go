package e2e

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-while/nntp-testkit/client"
	"github.com/go-while/nntp-testkit/fakeserver"
	"github.com/go-while/nntp-testkit/proc"
)

// A spool that runs out of space or a process out of file descriptors:
// NewsCache must answer every command (an error is fine), never crash,
// and never keep a cut-off article. The limits come from the shell's
// ulimit (nntp-testkit 0.5 proc.Options.Ulimit); a real full disk is a
// small tmpfs in a user namespace, where the system allows one.

// fullArticles: articles 1-3 (small, kept in the group database) and
// 4-8 (bigBody: each in its own .art file).
func fullArticles(e *env) {
	e.addArticles("test.alpha", 3)
	for n := int64(4); n <= 8; n++ {
		e.Store.AddArticle("test.alpha", groupArticle("test.alpha", n, bigBody()))
	}
}

// limitedSession runs one inetd session with the proc options changed by
// mod (called after the config is written), sends cmds and checks that
// each gets a reply, that a 220 carries the whole article and that
// newscache is not killed by a signal. It returns the greeting.
func limitedSession(t *testing.T, e *env, mod func(*proc.Options), cmds ...string) string {
	t.Helper()
	e.writeConf()
	o := e.procOpts("-i")
	mod(&o)
	p := proc.StartStdio(t, o)
	c := client.New(t, p.Conn())
	c.Deadline = 10 * time.Second
	greeting, err := c.ReadGreeting()
	if err == nil && strings.HasPrefix(greeting, "200") {
		for _, cmd := range cmds {
			code, line, err := c.TryCmd("%s", cmd)
			if err != nil {
				t.Errorf("%s: no reply (%v)", cmd, err)
				break
			}
			if code != 220 && code != 224 {
				continue
			}
			lines, err := c.TryReadDotLines()
			if err != nil {
				t.Errorf("%s: %q: %v", cmd, line, err)
				break
			}
			if code == 220 && len(lines) > 30 && lines[len(lines)-1] != bigBody()[0] {
				t.Errorf("%s: article cut off (%d lines)", cmd, len(lines))
			}
		}
		c.TryCmd("QUIT")
	}
	var ee *exec.ExitError
	if errors.As(p.Wait(), &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Errorf("newscache killed by %v (greeting %q)", ws.Signal(), greeting)
		}
	}
	return greeting
}

// wholeArticles checks, in a normal session, that every article of
// fullArticles is served whole.
func wholeArticles(t *testing.T, e *env) {
	t.Helper()
	c := e.session()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	for n := 1; n <= 8; n++ {
		code, line := c.Cmd("ARTICLE %d", n)
		if code != 220 {
			t.Errorf("ARTICLE %d: %q", n, line)
			continue
		}
		lines := c.ReadDotLines()
		if n >= 4 && (len(lines) < len(bigBody()) || lines[len(lines)-1] != bigBody()[0]) {
			t.Errorf("ARTICLE %d: %d lines, cut off (want the %d body lines)", n, len(lines), len(bigBody()))
		}
	}
	c.Cmd("QUIT")
}

var spoolCmds = []string{"GROUP test.alpha", "XOVER 1-8", "ARTICLE 1", "ARTICLE 4", "ARTICLE 5",
	"ARTICLE <test-alpha.2@upstream.test>", "ARTICLE 6", "ARTICLE 7", "ARTICLE 8", "XOVER 1-8"}

// requireFullSpool checks a statfs probe made inside the mount namespace;
// unlike an error log, this is independent of NewsCache's own reporting.
func requireFullSpool(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("tmpfs free-block probe: %v", err)
	}
	if got := strings.TrimSpace(string(b)); got != "0" {
		t.Fatalf("tmpfs free-block probe = %q, want 0 available blocks", got)
	}
}

// TestSpoolFewFiles: newscache with few file descriptors (ulimit -n): it
// cannot open the upstream connection, the group databases or the history
// files. It must answer and leave the spool usable.
func TestSpoolFewFiles(t *testing.T) {
	// (5: the lock file of the article spooler can't be opened on Linux,
	// 6 on FreeBSD; ObjLock threw an int there, and the session aborted
	// before the greeting)
	for _, n := range []int{5, 6, 8, 10, 12, 16} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			if n == 5 && runtime.GOOS == "freebsd" {
				// FreeBSD's group lookup needs more descriptors: the
				// daemon stops at setugid ("Cannot get grent"), with a
				// message, before the spooler; 6 covers ObjLock there
				t.Skip("FreeBSD: 5 descriptors are too few for getgrnam")
			}
			e := newEnv(t)
			e.Extra += "History on\n"
			fullArticles(e)
			greeting := limitedSession(t, e, func(o *proc.Options) {
				o.Ulimit = []string{fmt.Sprintf("-n %d", n)}
			}, spoolCmds...)
			if !strings.HasPrefix(greeting, "200") && !strings.HasPrefix(greeting, "400") {
				t.Errorf("greeting %q, want 200 or 400", greeting)
			}
			wholeArticles(t, e)
		})
	}
}

// fileSizeLimit makes the session's writes to a file beyond blocks fail
// with EFBIG, as writes fail on a full disk. SIGXFSZ keeps its default
// action (end the process) unless NewsCache ignores it; the test used to
// ignore it for NewsCache, which hid that a session under ulimit -f died
// at the first write beyond the limit.
func fileSizeLimit(blocks int) func(*proc.Options) {
	// POSIX sh/dash/ash count 512-byte blocks; non-POSIX bash counts KiB.
	// The existing-spool limit (16) is below the 22 KB article in either
	// unit, and the new-spool limit stays below the history's allocation.
	return func(o *proc.Options) {
		o.Ulimit = []string{fmt.Sprintf("-f %d", blocks)}
	}
}

// TestSpoolFileSizeLimit: writes to the spool fail (EFBIG). With a new
// spool NewsCache cannot create its databases and must say so (400)
// before it closes. With an existing spool an article whose .art file
// could not be written must not be kept cut off.
func TestSpoolFileSizeLimit(t *testing.T) {
	t.Run("new-spool", func(t *testing.T) {
		e := newEnv(t)
		e.Extra += "History on\n"
		fullArticles(e)
		if greeting := limitedSession(t, e, fileSizeLimit(40)); !strings.HasPrefix(greeting, "400") {
			t.Errorf("greeting %q, want 400 (the spool databases cannot be created)", greeting)
		}
	})
	t.Run("existing-spool", func(t *testing.T) {
		e := newEnv(t)
		e.Extra += "History on\n"
		fullArticles(e)
		c := e.session()
		c.Cmd("GROUP test.alpha")
		xover(t, c, 1, 2)
		c.Cmd("QUIT")
		limitedSession(t, e, fileSizeLimit(16), spoolCmds...)
		wholeArticles(t, e)
	})
}

// TestSpoolDiskFull: the spool is a tmpfs of a few hundred kB that fills
// up during the session (in a user namespace; skipped where the system
// does not allow one). The databases were grown with ftruncate and
// written through mmap, so a full disk ended with SIGBUS (with History
// on already at its first shard). Now there are errors where nothing
// fits (128 kB), no history (512 kB), or articles served but not kept
// (192 kB without History: the group database fits, not every .art file;
// a first session in the same spool reads the articles, and the session
// tested must not get them cut off from the spool).
func TestSpoolDiskFull(t *testing.T) {
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user and mount namespace here (unshare -rm: %v)", err)
	}
	for _, tc := range []struct {
		kb      int
		history bool
		first   string // commands of a first session in the same spool
	}{
		{128, true, ""},
		{512, true, ""},
		{192, false, `GROUP test.alpha\r\nARTICLE 4\r\nARTICLE 5\r\nARTICLE 6\r\nARTICLE 7\r\nARTICLE 8\r\nQUIT\r\n`},
	} {
		t.Run(fmt.Sprintf("%dk-history-%v", tc.kb, tc.history), func(t *testing.T) {
			e := newEnv(t)
			probe := filepath.Join(e.Dir, "tmpfs-free-blocks")
			if tc.history {
				e.Extra += "History on\n"
			}
			fullArticles(e)
			limitedSession(t, e, func(o *proc.Options) {
				// newscache runs as root of the namespace: no Username
				// and Groupname (setgroups is not allowed there)
				b, err := os.ReadFile(e.Conf)
				if err != nil {
					t.Fatal(err)
				}
				var conf []string
				for _, l := range strings.Split(string(b), "\n") {
					if !strings.HasPrefix(l, "Username ") && !strings.HasPrefix(l, "Groupname ") {
						conf = append(conf, l)
					}
				}
				if err := os.WriteFile(e.Conf, []byte(strings.Join(conf, "\n")), 0o644); err != nil {
					t.Fatal(err)
				}
				o.Env = append(o.Env, "FIRST="+tc.first, "PROBE="+probe)
				o.Args = append([]string{"-rm", "/bin/sh", "-c",
					fmt.Sprintf(`mount -t tmpfs -o size=%dk tmpfs "$0" || exit 99
[ -z "$FIRST" ] || printf "$FIRST" | "$@" >/dev/null 2>&1
"$@"
rc=$?
stat -f -c %%a "$0" > "$PROBE" || echo probe-failed > "$PROBE"
# Preserve the signal status that exec previously exposed to p.Wait().
if [ "$rc" -gt 128 ]; then kill -"$((rc - 128))" "$$"; fi
exit "$rc"`, tc.kb),
					e.Spool, o.Path}, o.Args...)
				o.Path = "unshare"
			}, spoolCmds...)
			requireFullSpool(t, probe)
		})
	}
}

// TestSpoolDiskFullDaemon: the daemon on a nearly full spool (tmpfs in a
// user namespace), History on. Client 1 reads the active list of an
// upstream with 3000 groups and the overview of a group of 20010
// articles, then an independent filler exhausts any remaining tmpfs space.
// Then 2000 new groups make the active list grow on the full disk; client 1
// stays connected. Client 2 (its
// own session process) must still be answered: a lock left held by
// client 1's session after the error (the flock of .active64, a group
// database or a history shard) kept every other session waiting. After
// the daemon stops, the spool must not be damaged: no .bad files, and
// newscacheclean runs through.
func TestSpoolDiskFullDaemon(t *testing.T) {
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user and mount namespace here (unshare -rm: %v)", err)
	}
	clean := filepath.Join(filepath.Dir(binPath(t)), "newscacheclean")
	if _, err := os.Stat(clean); err != nil {
		t.Skipf("newscacheclean not found next to the newscache binary")
	}
	// the history shards take about 9 MB: the sizes leave a little for
	// the active list and the group databases
	for _, kb := range []int{9600, 10400} {
		t.Run(fmt.Sprintf("%dk", kb), func(t *testing.T) { testDiskFullDaemon(t, kb, clean) })
	}
}

func testDiskFullDaemon(t *testing.T, kb int, clean string) {
	e := newEnv(t)
	// Timeouts: the active list is due again after a second
	e.Extra += "History on\nTimeouts 1 3600\n"
	e.MaxConnections = 4
	for i := 0; i < 3000; i++ {
		e.Store.AddGroup(fmt.Sprintf("test.many.group-with-a-longer-name.%04d", i), "")
	}
	// 20000 records fill the disk while client 1 reads them; the last
	// chunk of overview (20000-20010) is small, so that client 2 can ask
	// for one that couldn't be kept without waiting for this process's
	// fake upstream (under -race it took 20 s to send the chunk
	// 10000-19999 again, and that was inside the measured time)
	const last = 20010
	e.Store.AddGenerated(hugeGroup, "", fakeserver.Generator{Low: 1, High: last})
	out := filepath.Join(e.Dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	e.writeConf()
	o := e.procOpts("-n")
	// newscache runs as root of the namespace: no Username and Groupname
	b, err := os.ReadFile(e.Conf)
	if err != nil {
		t.Fatal(err)
	}
	var conf []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "Username ") && !strings.HasPrefix(l, "Groupname ") {
			conf = append(conf, l)
		}
	}
	if err := os.WriteFile(e.Conf, []byte(strings.Join(conf, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	// The tmpfs lives as long as the namespace: the shell keeps it, and
	// when it is stopped it checks the spool before it ends.
	script := fmt.Sprintf(`mount -t tmpfs -o size=%dk tmpfs "$SPOOL" || exit 99
"$@" & pid=$!
(
  while [ ! -e "$OUT/probe-request" ]; do sleep 0.05; done
  LC_ALL=C dd if=/dev/zero of="$SPOOL/.test-full-padding" bs=4096 2> "$OUT/fill.log"
  rc=$?
  if [ "$rc" -eq 0 ] || ! grep -q 'No space left on device' "$OUT/fill.log"; then
    echo filler-failed > "$OUT/probe.tmp"
    mv "$OUT/probe.tmp" "$OUT/probe-result"
    exit
  fi
  stat -f -c %%a "$SPOOL" > "$OUT/probe.tmp" || echo probe-failed > "$OUT/probe.tmp"
  mv "$OUT/probe.tmp" "$OUT/probe-result"
) & probe_pid=$!
trap 'kill $probe_pid 2>/dev/null; wait $probe_pid 2>/dev/null
kill $pid; wait $pid
find "$SPOOL" -name "*.bad" > "$OUT/bad.txt"
"$CLEAN" -c "$CONF" > "$OUT/clean.txt" 2>&1; echo $? > "$OUT/clean.rc"
exit 0' TERM
wait $pid`, kb)
	o.Env = append(o.Env, "SPOOL="+e.Spool, "OUT="+out, "CLEAN="+clean, "CONF="+e.Conf)
	o.Args = append([]string{"-rm", "/bin/sh", "-c", script, "nc", o.Path}, o.Args...)
	o.Path = "unshare"
	p := proc.StartTCP(t, o, e.Listen)

	// Client 1's first commands fill the cache from the fake upstream,
	// which runs in this process: setup, with a hang guard of 180 s for a
	// -race build on a busy machine. Every command after that, on the
	// full disk, must be answered completely within bound: they took at
	// most 0.12 s, also with -race, and a lock left held by another
	// session makes a session wait until that session ends (client 1 stays
	// connected, so for good; before, the 180 s let a held lock or a
	// stall of nearly three minutes pass).
	const setupDeadline = 180 * time.Second
	const bound = 5 * time.Second
	// Every command must succeed, also on the full disk (what can't be
	// kept is passed on from the upstream): an error reply comes at once
	// and would pass the time bound without sending the data.
	want := map[string]int{"LIST": 215, "GROUP": 211, "XOVER": 224, "ARTICLE": 220}
	run := func(name string, c *client.Conn, cmds ...string) {
		for _, cmd := range cmds {
			start := time.Now()
			code, line, err := c.TryCmd("%s", cmd)
			if err != nil {
				t.Fatalf("%s: %s: no reply within %v (%v)", name, cmd, c.Deadline, err)
			}
			verb, _, _ := strings.Cut(cmd, " ")
			if w, ok := want[verb]; !ok {
				t.Fatalf("%s: %s: no expected reply code for %s", name, cmd, verb)
			} else if code != w {
				t.Errorf("%s: %s: %q, want %d (passed on when it can't be kept)", name, cmd, line, w)
			}
			if code == 215 || code == 224 || code == 220 {
				lines, err := c.TryReadDotLines()
				if err != nil {
					t.Fatalf("%s: %s: %v", name, cmd, err)
				}
				var a, b int
				if n, _ := fmt.Sscanf(cmd, "XOVER %d-%d", &a, &b); n == 2 && len(lines) != b-a+1 {
					t.Errorf("%s: %s: %d records, want %d (passed on when they can't be kept)", name, cmd, len(lines), b-a+1)
				}
			}
			took := time.Since(start)
			t.Logf("%s: %s -> %.60s (%v)", name, cmd, line, took.Round(time.Millisecond))
			if c.Deadline == bound && took > bound {
				t.Errorf("%s: %s took %v on the full disk, want within %v (a lock held by another session?)", name, cmd, took.Round(time.Millisecond), bound)
			}
		}
	}
	session := func(name string, deadline time.Duration, keep bool, cmds ...string) *client.Conn {
		start := time.Now()
		c, err := client.TryDial(e.Listen, deadline)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if took := time.Since(start); deadline == bound && took > bound {
			t.Errorf("%s: greeting after %v, want within %v", name, took.Round(time.Millisecond), bound)
		}
		c = c.WithTB(t)
		run(name, c, cmds...)
		if !keep {
			c.TryCmd("QUIT")
			c.Close()
		}
		return c
	}
	c1 := session("client 1", setupDeadline, true, "LIST", "GROUP "+hugeGroup,
		fmt.Sprintf("XOVER 1-%d", last), fmt.Sprintf("ARTICLE %d", last-1))
	c1.Deadline = bound
	// The helper fills any remaining tmpfs blocks before the next LIST,
	// which must grow the active database while the filesystem is full.
	if err := os.WriteFile(filepath.Join(out, "probe-request"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(out, "probe-result")
	until := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(probe); err == nil {
			break
		} else if !os.IsNotExist(err) || time.Now().After(until) {
			t.Fatalf("tmpfs free-block probe did not finish: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	requireFullSpool(t, probe)
	for i := 0; i < 2000; i++ {
		e.Store.AddGroup(fmt.Sprintf("test.more.group-with-a-longer-name.%04d", i), "")
	}
	time.Sleep(1100 * time.Millisecond)
	run("client 1", c1, "LIST")
	session("client 2", bound, false, "LIST ACTIVE test.many.*.000?", "GROUP "+hugeGroup,
		"XOVER 1-100", "ARTICLE 50", "ARTICLE "+hugeID(60), fmt.Sprintf("XOVER 20000-%d", last))
	run("client 1 afterwards", c1, "GROUP "+hugeGroup, "XOVER 1-10")
	c1.TryCmd("QUIT")
	c1.Close()
	p.Stop()

	if bad, err := os.ReadFile(filepath.Join(out, "bad.txt")); err != nil {
		t.Errorf("the spool was not checked: %v", err)
	} else if s := strings.TrimSpace(string(bad)); s != "" {
		t.Errorf("damaged databases moved aside:\n%s", s)
	}
	if rc, err := os.ReadFile(filepath.Join(out, "clean.rc")); err != nil || strings.TrimSpace(string(rc)) != "0" {
		msg, _ := os.ReadFile(filepath.Join(out, "clean.txt"))
		t.Errorf("newscacheclean: exit %q (%v)\n%s", rc, err, msg)
	}
	if lf, err := os.ReadFile(filepath.Join(e.LogDir, "newscache.log")); err == nil {
		full := strings.Contains(string(lf), "cannot grow the file") ||
			strings.Contains(string(lf), "cannot create the file") ||
			strings.Contains(string(lf), "cannot store article")
		t.Logf("disk full reached: %v", full)
		if strings.Contains(string(lf), "damaged") {
			t.Errorf("the log reports a damaged database")
		}
	}
}

// TestSpoolEmptyArticleFile: the .art file of an article over 15 kB is
// empty (written by an older version on a full disk, or a crash). It was
// served as an article without anything ("503 internal error"); now the
// article comes from the news server again and the file is written anew.
// The same for a file NewsCache can't open.
func TestSpoolEmptyArticleFile(t *testing.T) {
	e := newEnv(t)
	fullArticles(e)
	c := e.session()
	c.Cmd("GROUP test.alpha")
	for _, n := range []int{4, 5} {
		if code, line := c.Cmd("ARTICLE %d", n); code != 220 {
			t.Fatalf("ARTICLE %d: %q", n, line)
		}
		c.ReadDotLines()
	}
	c.Cmd("QUIT")
	dir := filepath.Join(e.Spool, "test", "alpha")
	if err := os.Truncate(filepath.Join(dir, ".art4"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 { // root opens it anyway
		if err := os.Chmod(filepath.Join(dir, ".art5"), 0); err != nil {
			t.Fatal(err)
		}
	}
	before := e.Upstream.Count("ARTICLE")
	wholeArticles(t, e)
	if n := e.Upstream.Count("ARTICLE") - before; n < 1 {
		t.Errorf("upstream got %d ARTICLE, want article 4 fetched again", n)
	}
	if st, err := os.Stat(filepath.Join(dir, ".art4")); err != nil || st.Size() == 0 {
		t.Errorf(".art4 after the refetch: %v, size %v", err, st)
	}
}

// spoolPost posts an article with a body of n lines through a session
// started with mod (nil: none) and returns the reply code.
func spoolPost(t *testing.T, e *env, mod func(*proc.Options), n int) int {
	t.Helper()
	e.writeConf()
	o := e.procOpts("-i")
	if mod != nil {
		mod(&o)
	}
	p := proc.StartStdio(t, o)
	c := client.New(t, p.Conn())
	c.Strict = false
	c.Deadline = 10 * time.Second
	if _, err := c.ReadGreeting(); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	if code, line := c.Cmd("POST"); code != 340 {
		t.Fatalf("POST: %q", line)
	}
	var b strings.Builder
	b.WriteString("Newsgroups: test.alpha\r\nFrom: a@b.test\r\nSubject: spooled\r\n" +
		"Message-ID: <spooled.1@client.test>\r\n\r\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&b, "line %d of a body long enough to fill the spool file\r\n", i)
	}
	b.WriteString("LAST LINE\r\n.\r\n")
	c.Send(b.String())
	code, line, err := c.ReadStatus()
	if err != nil {
		t.Fatalf("POST: no reply: %v", err)
	}
	t.Logf("POST: %q", line)
	c.TryCmd("QUIT")
	p.Wait()
	return code
}

// TestSpoolPostFileSizeLimit: with the news server unreachable (here
// Options offline), a post goes to the outgoing spool (.artSpool) and
// updatenews posts it later. The spool file was written without a check:
// when the write failed (a full disk, here a file size limit), the client
// got "240 Article posted" and updatenews posted the cut-off article.
func TestSpoolPostFileSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit func(*proc.Options)
	}{{"spooled", nil}, {"write-fails", fileSizeLimit(8)}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			e.ServerOptions = "offline"
			c := e.session() // creates the spool before the limit
			c.Cmd("GROUP test.alpha")
			c.Cmd("QUIT")
			code := spoolPost(t, e, tc.limit, 400)
			ents, _ := os.ReadDir(filepath.Join(e.Spool, ".artSpool"))
			var files []string
			for _, en := range ents {
				files = append(files, en.Name())
			}
			if tc.limit == nil {
				if code != 240 || len(files) != 1 {
					t.Errorf("POST: %d with %q in .artSpool, want 240 and one file", code, files)
				}
			} else if code != 441 || len(files) != 0 {
				// after the article only 240 or 441 (RFC 3977 6.3.1); it was 449
				t.Errorf("POST that could not be spooled: %d with %q in .artSpool, want 441 and nothing", code, files)
			}
			e.ServerOptions = ""
			e.writeConf()
			if out, err := exec.Command(updatenewsBin(t, e), "-c", e.Conf).CombinedOutput(); err != nil {
				t.Errorf("updatenews: %v\n%s", err, out)
			}
			posted := e.Store.Posted()
			for _, a := range posted {
				if len(a.Body) != 400 || a.Body[len(a.Body)-1] != "LAST LINE" {
					t.Errorf("updatenews posted a cut-off article: %d body lines", len(a.Body))
				}
			}
			if want := map[bool]int{true: 1, false: 0}[tc.limit == nil]; len(posted) != want {
				t.Errorf("updatenews posted %d articles, want %d", len(posted), want)
			}
		})
	}
}

// TestIndexResizeDiskFull: the news server's first article number rose
// (expiry), and the spool can't take the group's smaller index (ulimit -f
// below the database's size: every new table needs the file to grow).
// The new table failed with SystemError, nothing caught it, and every
// command on the group answered 403 while the disk stayed full. Now the
// old index stays and the group is read as before.
func TestIndexResizeDiskFull(t *testing.T) {
	const group, last = "test.dense", int64(20000)
	e := newEnv(t)
	e.Store.AddGenerated(group, "", fakeserver.Generator{Low: 1, High: last})
	c := e.session()
	if code, line := c.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	if n := len(xover(t, c, 1, last)); n != int(last) {
		t.Fatalf("first XOVER: %d records, want %d", n, last)
	}
	c.Cmd("QUIT")

	// articles 1 and 2 expired on the news server
	e.Store = fakeserver.NewStore()
	e.Store.AddGenerated(group, "", fakeserver.Generator{Low: 3, High: last})
	upstreamWith(t, e, fakeserver.Options{})
	time.Sleep(1100 * time.Millisecond) // (GroupTimeout 0: the numbers are due)
	e.writeConf()
	o := e.procOpts("-i")
	o.Ulimit = []string{"-f 1024"} // under the database, over the log
	p := proc.StartStdio(t, o)
	c = client.New(t, p.Conn())
	c.Deadline = 60 * time.Second
	if _, err := c.ReadGreeting(); err != nil {
		t.Fatalf("greeting: %v", err)
	}
	if code, line := c.Cmd("GROUP %s", group); code != 211 || !strings.HasPrefix(line, fmt.Sprintf("211 %d 3 %d ", last-2, last)) {
		t.Fatalf("GROUP with the disk full: %q, want 211 %d 3 %d", line, last-2, last)
	}
	code, line, err := c.TryCmd("XOVER 3-12")
	if err != nil || code != 224 {
		t.Fatalf("XOVER 3-12 with the disk full: %q (%v), want 224", line, err)
	}
	got, err := c.TryReadDotLines()
	if err != nil {
		t.Fatalf("XOVER 3-12: %v", err)
	}
	wantNumbers(t, "XOVER 3-12 with the disk full", xoverNumbers(t, got), 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	if code, line, err := c.TryCmd("ARTICLE 5"); err != nil || code != 220 {
		t.Errorf("ARTICLE 5 with the disk full: %q (%v), want 220", line, err)
	} else {
		c.TryReadDotLines()
	}
	if log := e.logFile(); !strings.Contains(log, "can't be resized, keeping it") {
		t.Errorf("the index was resized after all (the test didn't fill the disk):\n%s", log)
	}
	c.TryCmd("QUIT")
}
