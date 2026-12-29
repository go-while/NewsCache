package e2e

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	testkit "github.com/go-while/nntp-testkit"
	"github.com/go-while/nntp-testkit/client"
	"github.com/go-while/nntp-testkit/fakeserver"
)

// Upstream servers that behave like real ones rather than like the RFC:
// old LISTGROUP, only one of OVER/XOVER, other replies for empty ranges,
// last numbers that go down, emptied groups, connection limits. The fake
// upstream gets these behaviours from nntp-testkit (StoreOptions,
// Options.MaxConns).

// upstreamWith replaces the env's upstream by one serving e.Store with
// the given options (Store is set here).
func upstreamWith(t *testing.T, e *env, o fakeserver.Options) {
	t.Helper()
	o.Store = e.Store
	e.Upstream = fakeserver.New(t, o)
}

// A peer that never terminates LISTGROUP must not keep a client session
// forever or leave a success terminator after its range budget is exceeded.
func TestUpstreamEndlessListgroupBound(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	upstreamWith(t, e, fakeserver.Options{
		Deadline: 10 * time.Second,
		Faults:   fakeserver.Faults{Endless: map[string]bool{"LISTGROUP": true}},
	})
	e.standalone()
	c := e.dial()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	if err := c.Conn.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c.Conn, "LISTGROUP test.alpha 1-1\r\n"); err != nil {
		t.Fatal(err)
	}
	status, err := c.R.ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "211 ") {
		t.Fatalf("LISTGROUP status: %q, %v", status, err)
	}
	for {
		line, err := c.R.ReadString('\n')
		if err != nil {
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatalf("endless LISTGROUP held the client open: %v", err)
			}
			break
		}
		if line == ".\r\n" {
			t.Fatal("endless LISTGROUP was incorrectly terminated as a complete reply")
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for e.Upstream.Open() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.Upstream.Open(); n != 0 {
		t.Errorf("endless upstream connections still open: %d", n)
	}
	for _, line := range e.Upstream.Lines() {
		if strings.EqualFold(strings.TrimSpace(line), "QUIT") {
			t.Errorf("sent QUIT instead of aborting the unfinished reply: %q", line)
		}
	}
}

// A disconnected downstream must stop a streamed LISTGROUP instead of
// draining the rest of an endless upstream reply to reuse its connection.
func TestUpstreamListgroupClientDisconnect(t *testing.T) {
	e := newEnv(t)
	e.Store.AddGroup("test.alpha", "large range")
	for _, n := range []int64{1, 1000000} {
		e.Store.AddArticle("test.alpha", groupArticle("test.alpha", n, []string{"body"}))
	}
	upstreamWith(t, e, fakeserver.Options{
		Deadline: 15 * time.Second,
		Faults:   fakeserver.Faults{Endless: map[string]bool{"LISTGROUP": true}},
	})
	e.standalone()
	c := e.dial()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	if err := c.Conn.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c.Conn, "LISTGROUP test.alpha 1-1000000\r\n"); err != nil {
		t.Fatal(err)
	}
	status, err := c.R.ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "211 ") {
		t.Fatalf("LISTGROUP status: %q, %v", status, err)
	}
	c.Close()
	deadline := time.Now().Add(4 * time.Second)
	for e.Upstream.Open() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.Upstream.Open(); n != 0 {
		t.Fatalf("upstream still open after client disconnected: %d", n)
	}
}

// Incomplete OVER or cached/prefetch LISTGROUP must not mark the chunk fresh:
// a second prefetch must ask the upstream again.
func TestUpstreamEndlessPrefetchNotFresh(t *testing.T) {
	for _, tc := range []struct{ mode, command, status string }{
		{"-o", "OVER", "224 overview follows"},
		{"-g", "LISTGROUP", "211 1 1000 1000 test.alpha"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			e := newEnv(t)
			e.Store.AddGroup("test.alpha", "one missing record")
			e.Store.AddArticle("test.alpha", groupArticle("test.alpha", 1000, []string{"body"}))
			e.GroupTimeout = 3600
			upstreamWith(t, e, fakeserver.Options{
				Deadline: 10 * time.Second,
				Faults: fakeserver.Faults{
					Override: map[string][]string{tc.command: {tc.status, "."}},
					Endless:  map[string]bool{tc.command: true},
				},
			})
			prefetch := filepath.Join(e.Dir, "prefetch")
			if err := os.WriteFile(prefetch, []byte("test.alpha\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			e.Extra = "PrefetchFile " + prefetch
			e.writeConf()
			bin := updatenewsBin(t, e)
			for n := 1; n <= 2; n++ {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				out, err := exec.CommandContext(ctx, bin, "-c", e.Conf, tc.mode).CombinedOutput()
				ctxErr := ctx.Err()
				cancel()
				if ctxErr != nil {
					t.Fatalf("prefetch %d did not stop endless %s: %v\n%s", n, tc.command, ctxErr, out)
				}
				if err != nil {
					t.Fatalf("prefetch %d: %v\n%s", n, err, out)
				}
				if got := e.Upstream.Count(tc.command); got < n {
					t.Fatalf("prefetch %d: upstream %s count %d; incomplete chunk was not retried", n, tc.command, got)
				}
			}
		})
	}
}

// The test build shortens only the compiled-in limits; there is no runtime
// product setting. A peer dribbles one line with no newline, so neither the
// per-line size cap nor a per-read timeout can stop it by themselves.
func TestUpstreamPartialActiveDeadline(t *testing.T) {
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SHORT_REPLY_LIMITS build")
	}
	for _, tlsEnabled := range []bool{false, true} {
		name := "plain"
		if tlsEnabled {
			name = "tls"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if tlsEnabled {
				requireTLS(t, e.Bin)
			}
			started := make(chan time.Time, 1)
			e.Upstream = fakeserver.New(t, fakeserver.Options{Handler: func(c *fakeserver.Conn) {
				for {
					line, err := c.ReadLine()
					if err != nil {
						return
					}
					fields := strings.Fields(line)
					if len(fields) == 0 {
						return
					}
					switch strings.ToUpper(fields[0]) {
					case "MODE":
						if c.WriteLines("200 reader ready") != nil {
							return
						}
					case "LIST":
						if len(fields) < 2 || !strings.EqualFold(fields[1], "ACTIVE") {
							if c.WriteLines("500 unsupported") != nil {
								return
							}
							continue
						}
						if c.WriteLines("215 active list follows") != nil {
							return
						}
						select {
						case started <- time.Now():
						default:
						}
						for {
							if _, err := c.Raw().Write([]byte("x")); err != nil {
								return
							}
							time.Sleep(100 * time.Millisecond)
						}
					default:
						if c.WriteLines("500 unsupported") != nil {
							return
						}
					}
				}
			}})
			e.ServerLines = "    ReadTimeout 20\n    Retries 0"
			if tlsEnabled {
				ca := newTestCA(t, e.Dir)
				proxy := newTLSProxy(t, e.Upstream.Addr(), ca.serverCert(t, []string{"localhost"}, validFrom, validUntil), false, false)
				e.ServerHost, e.ServerPort = "localhost", proxy.port()
				e.ServerOptions = "ssl"
				e.ServerLines += "\n    TLSCAFile " + ca.file
			}
			e.writeConf()
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, updatenewsBin(t, e), "-c", e.Conf, "-a")
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			var begin time.Time
			select {
			case begin = <-started:
			case err := <-done:
				t.Fatalf("updatenews exited before active reply: %v\n%s", err, output.String())
			case <-time.After(6 * time.Second):
				cancel()
				<-done
				t.Fatal("updatenews did not request LIST ACTIVE")
			}
			select {
			case err := <-done:
				elapsed := time.Since(begin)
				if elapsed < time.Second || elapsed > 4*time.Second {
					t.Errorf("partial reply ended after %v, want 1..4 seconds (err %v)\n%s", elapsed, err, output.String())
				}
			case <-time.After(4 * time.Second):
				cancel()
				<-done
				t.Fatalf("partial active line exceeded whole-reply deadline\n%s", output.String())
			}
		})
	}
}

// One refresh at a time: the refresh lock (<spool>/.active.refresh) is taken
// before LIST ACTIVE is issued, not the database's lock (which is only held
// while the parsed list is stored). Hold the first upstream status, while a
// second already-greeted client asks for a refresh: it must not send its own
// LIST ACTIVE while the first is fetching. Here the list starts empty, so the
// second client waits for the refresh lock instead of serving a stale list
// (with a list already stored it is served at once, see
// TestActiveRefreshBlocksGroup). Timeout zero makes it fetch once more after
// the first completed, so exactly two requests are expected.
func TestActiveRefreshLockBeforeUpstream(t *testing.T) {
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SHORT_REPLY_LIMITS build")
	}
	e := newEnv(t)
	e.Extra = "Timeouts 0 3600"
	e.ServerLines = "    ReadTimeout 20\n    Retries 0"
	first := make(chan struct{})
	second := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var requests atomic.Int32
	e.Upstream = fakeserver.New(t, fakeserver.Options{Handler: func(c *fakeserver.Conn) {
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) == 0 {
				return
			}
			switch strings.ToUpper(fields[0]) {
			case "MODE":
				if c.WriteLines("200 reader ready") != nil {
					return
				}
			case "LIST":
				if len(fields) < 2 || !strings.EqualFold(fields[1], "ACTIVE") {
					if c.WriteLines("500 unsupported") != nil {
						return
					}
					continue
				}
				switch requests.Add(1) {
				case 1:
					close(first)
					<-release
				case 2:
					close(second)
				}
				if c.WriteLines("215 active list follows", "test.alpha 1 1 y", ".") != nil {
					return
				}
			case "QUIT":
				_ = c.WriteLines("205 bye")
				return
			default:
				if c.WriteLines("500 unsupported") != nil {
					return
				}
			}
		}
	}})
	t.Cleanup(unblock)
	a, b := e.session(), e.session()
	a.Deadline, b.Deadline = 10*time.Second, 10*time.Second
	if err := a.Send("LIST ACTIVE\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(6 * time.Second):
		t.Fatal("first client did not request LIST ACTIVE upstream")
	}
	if err := b.Send("LIST ACTIVE\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
		t.Fatal("second client sent LIST ACTIVE while the first refresh was still running: the refresh lock was not held")
	case <-time.After(2500 * time.Millisecond):
	}
	unblock()
	for name, c := range map[string]*client.Conn{"first": a, "second": b} {
		code, line, err := c.ReadStatus()
		if err != nil || code != 215 {
			t.Fatalf("%s client LIST ACTIVE: %d %q: %v", name, code, line, err)
		}
		lines, err := c.TryReadDotLines()
		if err != nil || len(lines) != 1 || lines[0] != "test.alpha 1 1 y" {
			t.Fatalf("%s client list: %q: %v", name, lines, err)
		}
	}
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("second client did not refresh after the first completed")
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("got %d upstream LIST ACTIVE requests, want 2", got)
	}
}

// Verify both ACTIVE budgets, including actual wire bytes hidden by line-end
// normalization, then confirm a later process can refresh the same database.
func TestUpstreamActiveReplyLimits(t *testing.T) {
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SHORT_REPLY_LIMITS file-log build")
	}
	for _, extraCR := range []int{0, 128} {
		name := "rows"
		if extraCR != 0 {
			name = "wire-bytes"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var attempts atomic.Int32
			row := "test.alpha 1 1 y" + strings.Repeat("\r", extraCR)
			e.Upstream = fakeserver.New(t, fakeserver.Options{Handler: func(c *fakeserver.Conn) {
				for {
					line, err := c.ReadLine()
					if err != nil {
						return
					}
					fields := strings.Fields(line)
					if len(fields) == 0 {
						return
					}
					switch strings.ToUpper(fields[0]) {
					case "MODE":
						if c.WriteLines("200 reader ready") != nil {
							return
						}
					case "LIST":
						if len(fields) < 2 || !strings.EqualFold(fields[1], "ACTIVE") {
							if c.WriteLines("500 unsupported") != nil {
								return
							}
							continue
						}
						if attempts.Add(1) > 1 {
							if c.WriteLines("215 active", "test.alpha 1 1 y", ".") != nil {
								return
							}
							continue
						}
						if c.WriteLines("215 active") != nil {
							return
						}
						for {
							if c.WriteLines(row) != nil {
								return
							}
						}
					case "QUIT":
						c.WriteLines("205 bye")
						return
					default:
						if c.WriteLines("500 unsupported") != nil {
							return
						}
					}
				}
			}})
			e.ServerLines = "    ReadTimeout 10\n    Retries 0"
			e.writeConf()
			bin := updatenewsBin(t, e)
			run := func(stage string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				out, err := exec.CommandContext(ctx, bin, "-c", e.Conf, "-a").CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("updatenews %s exceeded its test deadline: %v\n%s", stage, ctx.Err(), out)
				}
				if err != nil {
					t.Fatalf("updatenews: %v\n%s", err, out)
				}
			}
			run("first transfer")
			// the exact limit is only in the file log; a syslog build
			// still checks that the second transfer refreshes the list
			if mode, err := logMode(e.Bin); err != nil {
				t.Fatal(err)
			} else if mode != "syslog" {
				log, err := os.ReadFile(filepath.Join(e.LogDir, "newscache_updatenews.log"))
				if err != nil {
					t.Fatalf("read file-log diagnostic: %v", err)
				}
				wantRows := 65
				if extraCR != 0 {
					wantRows = 4096/(len(row)+2) + 1
				}
				want := fmt.Sprintf("upstream reply limit exceeded: rows=%d bytes=", wantRows)
				if !strings.Contains(string(log), want) {
					t.Fatalf("missing %q in log:\n%s", want, log)
				}
			}
			run("second transfer")
			if attempts.Load() < 2 {
				t.Fatalf("second process did not refresh active DB: %d requests", attempts.Load())
			}
		})
	}
}

// expectOver runs OVER a-b and requires 423 when the range has no articles.
func expectOver(t *testing.T, c *client.Conn, a, b int64, want ...int64) {
	t.Helper()
	code, line := c.Cmd("OVER %d-%d", a, b)
	if len(want) == 0 {
		if code != 423 {
			if code == 224 {
				c.ReadDotLines()
			}
			t.Errorf("OVER %d-%d: %q, want 423", a, b, line)
		}
		return
	}
	if code != 224 {
		t.Errorf("OVER %d-%d: %q, want 224 with %v", a, b, line, want)
		return
	}
	wantNumbers(t, fmt.Sprintf("OVER %d-%d", a, b), xoverNumbers(t, c.ReadDotLines()), want...)
}

// TestUpstreamOldListgroup: servers of RFC 977/2980 reject the range form
// of LISTGROUP (501) or ignore the range and list the whole group.
// NewsCache asks for one chunk at a time and must neither use numbers
// outside it nor pass them on to a client that asked for a range.
func TestUpstreamOldListgroup(t *testing.T) {
	for _, mode := range []string{"reject", "ignore"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			e.Store.AddGroup(bigGroup, "two chunks")
			for _, n := range []int64{1, 2, 3, 20001, 20002, 20003} {
				e.Store.AddArticle(bigGroup, groupArticle(bigGroup, n, []string{"body"}))
			}
			upstreamWith(t, e, fakeserver.Options{StoreOpts: fakeserver.StoreOptions{ListgroupRange: mode}})
			c := e.session()
			if code, line := c.Cmd("GROUP %s", bigGroup); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
			expectOver(t, c, 20001, 20010, 20001, 20002, 20003)
			expectOver(t, c, 1, 10, 1, 2, 3)
			code, line := c.Cmd("LISTGROUP %s 20001-20010", bigGroup)
			if code != 211 {
				t.Fatalf("LISTGROUP range: %q", line)
			}
			if lg := strings.Join(c.ReadDotLines(), " "); lg != "20001 20002 20003" {
				t.Errorf("LISTGROUP 20001-20010: %q", lg)
			}
			c.Cmd("QUIT")

			if mode != "ignore" {
				return
			}
			// with a LISTGROUP (even one that ignores the range) an
			// expired article goes at the next sync
			e.Store.RemoveArticle(bigGroup, 20002)
			time.Sleep(1100 * time.Millisecond)
			c = e.session()
			c.Cmd("GROUP %s", bigGroup)
			expectOver(t, c, 20001, 20010, 20001, 20003)
			expectOver(t, c, 1, 10, 1, 2, 3)
			c.Cmd("QUIT")
		})
	}
}

// TestUpstreamOverVariants: servers with only XOVER or only OVER, and
// servers that answer an empty range with 420 or an empty 224.
func TestUpstreamOverVariants(t *testing.T) {
	for _, tc := range []struct {
		name string
		so   fakeserver.StoreOptions
	}{
		{"xover-only", fakeserver.StoreOptions{NoOver: true}},
		{"over-only", fakeserver.StoreOptions{NoXover: true}},
		{"empty-420", fakeserver.StoreOptions{EmptyOverReply: []string{"420 No article(s) selected"}}},
		{"empty-224", fakeserver.StoreOptions{EmptyOverReply: []string{"224 Overview information follows", "."}}},
		{"empty-420-no-listgroup", fakeserver.StoreOptions{EmptyOverReply: []string{"420 No article(s) selected"}, ListgroupRange: "reject"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.Store.AddGroup(bigGroup, "holes")
			for _, n := range []int64{1, 2, 3, 10} {
				e.Store.AddArticle(bigGroup, groupArticle(bigGroup, n, []string{"body"}))
			}
			upstreamWith(t, e, fakeserver.Options{StoreOpts: tc.so})
			c := e.session()
			if code, line := c.Cmd("GROUP %s", bigGroup); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
			expectOver(t, c, 4, 9)
			expectOver(t, c, 1, 20, 1, 2, 3, 10)
			expectOver(t, c, 11, 20)
			if code, line := c.Cmd("XHDR subject 10"); code != 221 {
				t.Errorf("XHDR: %q", line)
			} else if hd := c.ReadDotLines(); len(hd) != 1 || !strings.HasPrefix(hd[0], "10 article 10") {
				t.Errorf("XHDR: %q", hd)
			}
			if code, line := c.Cmd("ARTICLE 10"); code != 220 {
				t.Errorf("ARTICLE 10: %q", line)
			} else {
				c.ReadDotLines()
			}
			c.Cmd("QUIT")
		})
	}
}

// TestUpstreamLastNumberDown: a server whose last number is its highest
// existing article (not a high-water mark): cancelling the newest article
// lowers it. And a server farm whose frontends lag behind: one connection
// reports a lower last number than the one before. The articles below
// stay cached either way (#61), on the same upstream without a restart.
func TestUpstreamLastNumberDown(t *testing.T) {
	e := newEnv(t)
	e.Store = numberedStore(1, 5)
	var lag atomic.Int64
	numbers := func(conn int, g fakeserver.Group) fakeserver.Group {
		g = e.Store.HighestExisting(conn, g)
		g.High -= lag.Load()
		return g
	}
	upstreamWith(t, e, fakeserver.Options{StoreOpts: fakeserver.StoreOptions{GroupNumbers: numbers}})
	read := func(what string, want ...int64) {
		t.Helper()
		c := e.session()
		c.Cmd("GROUP %s", bigGroup)
		expectOver(t, c, 1, 5, want...)
		for _, n := range want {
			if code, line := c.Cmd("ARTICLE %d", n); code != 220 {
				t.Errorf("%s: ARTICLE %d: %q", what, n, line)
				continue
			}
			c.ReadDotLines()
		}
		c.Cmd("QUIT")
		time.Sleep(1100 * time.Millisecond)
	}
	read("first read", 1, 2, 3, 4, 5)
	fetched := e.Upstream.Count("ARTICLE")

	id5 := fmt.Sprintf("<%s.5@upstream.test>", strings.ReplaceAll(bigGroup, ".", "-"))
	if e.Store.Cancel(id5) != 1 {
		t.Fatal("cancel")
	}
	read("article 5 cancelled", 1, 2, 3, 4)
	if got := e.Upstream.Count("ARTICLE"); got != fetched {
		t.Errorf("after last 5 -> 4, %d cached articles were fetched again", got-fetched)
	}

	lag.Store(1) // a frontend one article behind: last 3
	read("lagging frontend", 1, 2, 3)
	lag.Store(0)
	read("frontend caught up", 1, 2, 3, 4)

	// article 4 went with the lagging frontend's last number and is
	// fetched once more; 1-3 stayed in the spool throughout
	if n := e.Upstream.Count("ARTICLE") - fetched; n != 1 {
		t.Errorf("%d articles fetched again, want 1 (article 4)", n)
	}
	e.Store.AddArticle(bigGroup, groupArticle(bigGroup, 5, []string{"body of article 5"}))
	read("article 5 restored", 1, 2, 3, 4, 5)
	if n := e.Upstream.Count("ARTICLE") - fetched; n != 2 {
		t.Errorf("%d articles fetched again, want 2 (articles 4 and 5)", n)
	}
}

// TestUpstreamEmptiedGroup: every article of a cached group expires. The
// server reports the group as "211 0 0 0" or with low = high+1 (RFC 3977
// 6.1.1.2); the cached articles go either way.
func TestUpstreamEmptiedGroup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		numbers func(int, fakeserver.Group) fakeserver.Group
	}{
		{"low-above-high", nil},
		{"zero", func(_ int, g fakeserver.Group) fakeserver.Group {
			if g.Count == 0 {
				g.Low, g.High = 0, 0
			}
			return g
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.Store = numberedStore(1, 3)
			upstreamWith(t, e, fakeserver.Options{StoreOpts: fakeserver.StoreOptions{GroupNumbers: tc.numbers}})
			c := e.session()
			c.Cmd("GROUP %s", bigGroup)
			expectOver(t, c, 1, 3, 1, 2, 3)
			c.Cmd("ARTICLE 1")
			c.ReadDotLines()
			c.Cmd("QUIT")

			e.Store.Expire(bigGroup, 100)
			time.Sleep(1100 * time.Millisecond)
			c = e.session()
			code, line := c.Cmd("GROUP %s", bigGroup)
			if code != 211 || !strings.HasPrefix(line, "211 0 ") {
				t.Errorf("GROUP of the emptied group: %q, want 211 0 ...", line)
			}
			expectOver(t, c, 1, 3)
			if code, line := c.Cmd("ARTICLE 1"); code != 423 && code != 420 {
				t.Errorf("ARTICLE 1 after the group emptied: %q", line)
				if code == 220 {
					c.ReadDotLines()
				}
			}
			if code, line := c.Cmd("STAT 2"); code != 423 && code != 420 {
				t.Errorf("STAT 2 after the group emptied: %q", line)
			}
			c.Cmd("QUIT")
		})
	}
}

// TestGroupEmptyInActiveList: a group the news server lists with "0 0" is
// empty; GROUP and LISTGROUP gave its count as 1 until GroupTimeout.
func TestGroupEmptyInActiveList(t *testing.T) {
	e := newEnv(t)
	e.Store.AddGroup("test.empty", "no articles")
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Override: map[string][]string{"LIST": {"215 list", "test.empty 0 0 y", "."}},
	}})
	e.GroupTimeout = 600
	c := e.session()
	if code, line := c.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE: %q", line)
	} else if l := c.ReadDotLines(); !containsLine(l, "test.empty 0 0 y") {
		t.Fatalf("LIST ACTIVE: %q, want test.empty 0 0 y", l)
	}
	for _, cmd := range []string{"GROUP", "LISTGROUP"} {
		if code, line := c.Cmd("%s test.empty", cmd); code != 211 || !strings.HasPrefix(line, "211 0 0 0 test.empty") {
			t.Errorf("%s: %q, want 211 0 0 0", cmd, line)
		} else if cmd == "LISTGROUP" {
			if l := c.ReadDotLines(); len(l) != 0 {
				t.Errorf("LISTGROUP: %q, want no numbers", l)
			}
		}
	}
}

// TestUpstreamTooManyConnections: the provider's connection limit is
// reached ("502 Too many connections" as greeting). The client gets an
// error for the command that needed the server, the session goes on, and
// the next session works once a connection is free.
func TestUpstreamTooManyConnections(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 2)
	upstreamWith(t, e, fakeserver.Options{MaxConns: 1})
	busy := client.Dial(t, e.Upstream.Addr()) // takes the one connection

	c := e.session()
	code, line := c.Cmd("GROUP test.alpha")
	if code == 211 {
		t.Errorf("GROUP with the upstream full: %q", line)
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Errorf("DATE after the failed GROUP: %q, the session should go on", line)
	}
	if code, line := c.Cmd("QUIT"); code != 205 {
		t.Errorf("QUIT: %q", line)
	}

	busy.Cmd("QUIT")
	e.Upstream.WaitOpen(t, 0, 2*time.Second)
	c = e.session()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Errorf("GROUP with a free connection: %q", line)
	}
	expectOver(t, c, 1, 2, 1, 2)
	c.Cmd("QUIT")
}

// TestHistoryUnusualMessageIDs: message-IDs real articles have that are
// unusual: quotes and other specials in the local part, a domain literal,
// one close to the 250-character limit (RFC 5536). With History on they
// are served from the spool by message-ID like any other.
func TestHistoryUnusualMessageIDs(t *testing.T) {
	e := historyEnv(t)
	long := "<" + strings.Repeat("x", 230) + "@long.example>"
	ids := []string{
		`<"quoted.local"@upstream.test>`,
		`<a/b=c?d{e}%f!g@upstream.test>`,
		`<id@[127.0.0.1]>`,
		`<UPPER.lower@Upstream.TEST>`,
		long,
		`<no-at>`,
	}
	e.Store.AddGroup("test.ids", "unusual ids")
	for i, id := range ids {
		e.Store.AddArticle("test.ids", fakeserver.Article{
			Number:    int64(i + 1),
			MessageID: id,
			Headers:   []string{"From: poster@upstream.test", fmt.Sprintf("Subject: id %d", i+1), "Newsgroups: test.ids"},
			Body:      []string{"body"},
		})
	}
	c := e.session()
	c.Cmd("GROUP test.ids")
	expectOver(t, c, 1, 6, 1, 2, 3, 4, 5, 6)
	for _, id := range ids {
		if code, line := c.Cmd("ARTICLE %s", id); code != 220 || !strings.Contains(line, id) {
			t.Errorf("ARTICLE %s: %q", id, line)
		} else {
			c.ReadDotLines()
		}
	}
	c.Cmd("QUIT")

	from := len(e.Upstream.Lines())
	c = e.session()
	for _, id := range ids {
		if code, line := c.Cmd("STAT %s", id); code != 223 || !strings.Contains(line, id) {
			t.Errorf("STAT %s from the spool: %q", id, line)
		}
	}
	c.Cmd("QUIT")
	for _, l := range e.Upstream.Lines()[from:] {
		if strings.Contains(l, "<") {
			t.Errorf("upstream got %q; the spool has the article", l)
		}
	}
}

// TestClientPipelining: newsreaders send several commands without
// waiting for the replies (RFC 3977 3.5). The replies come in order.
func TestClientPipelining(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	c := e.session()
	if err := c.Send("GROUP test.alpha\r\nXOVER 1-3\r\nARTICLE 2\r\nSTAT 3\r\nNEXT\r\nDATE\r\n"); err != nil {
		t.Fatal(err)
	}
	expect := func(code int) string {
		t.Helper()
		line, err := c.ReadLine()
		if err != nil {
			t.Fatalf("reading the reply %d: %v", code, err)
		}
		if !strings.HasPrefix(line, fmt.Sprint(code)) {
			t.Fatalf("reply %q, want %d", line, code)
		}
		return line
	}
	expect(211)
	expect(224)
	if ov := c.ReadDotLines(); len(ov) != 3 {
		t.Errorf("XOVER: %q", ov)
	}
	expect(220)
	c.ReadDotLines()
	expect(223)
	expect(421)
	expect(111)
	c.Cmd("QUIT")
}

// TestUpstreamOverRangeCap: providers that return at most so many
// overview records per OVER, whatever the range. NewsCache asked for a
// run of up to a whole chunk and took the rest of the range for articles
// without a record: XOVER 1-25 showed 10 articles. It now asks again
// after the last record it got. Also for an upstream without LISTGROUP
// ranges and for a not-cached server, which fetch their records the
// same way.
func TestUpstreamOverRangeCap(t *testing.T) {
	for _, tc := range []struct {
		name, options string
		so            fakeserver.StoreOptions
	}{
		{"cached", "", fakeserver.StoreOptions{MaxOverRange: 10}},
		{"no-listgroup", "", fakeserver.StoreOptions{MaxOverRange: 10, ListgroupRange: "reject"}},
		{"not-cached", "not-cached", fakeserver.StoreOptions{MaxOverRange: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.ServerOptions = tc.options
			e.Store.AddGroup(bigGroup, "capped")
			var all []int64
			for n := int64(1); n <= 25; n++ {
				e.Store.AddArticle(bigGroup, groupArticle(bigGroup, n, []string{"body"}))
				all = append(all, n)
			}
			upstreamWith(t, e, fakeserver.Options{StoreOpts: tc.so})
			c := e.session()
			c.Cmd("GROUP %s", bigGroup)
			expectOver(t, c, 1, 25, all...)
			expectOver(t, c, 20, 25, 20, 21, 22, 23, 24, 25)
			c.Cmd("QUIT")
			if n := e.Upstream.Count("OVER"); n > 4 {
				t.Errorf("%d OVER requests for 25 records, 10 per reply", n)
			}
		})
	}
}

// TestUpstreamLoginExpired: the upstream server asks for the login again
// in the middle of a session (480 to an OVER, and to an XOVER after it),
// as servers do when a login times out. NewsCache logs in when it
// connects; it must log in again and repeat the command, not take the
// 480 for "no OVER" and then "no XOVER" and give up on the overview.
func TestUpstreamLoginExpired(t *testing.T) {
	e := newEnv(t)
	e.Store = numberedStore(1, 3)
	e.Store.AddGroup("alt.other", "second group")
	e.Store.AddArticle("alt.other", groupArticle("alt.other", 1, []string{"body"}))
	e.ServerLines = "    User tester\n    Password secret"
	f := fakeserver.Faults{
		Override:      map[string][]string{"OVER": {"480 Authentication required"}, "XOVER": {"480 Authentication required"}},
		OverrideFrom:  map[string]int{"OVER": 2, "XOVER": 1},
		OverrideTimes: map[string]int{"OVER": 1, "XOVER": 1},
	}
	upstreamWith(t, e, fakeserver.Options{StoreOpts: fakeserver.StoreOptions{User: "tester", Pass: "secret"}, Faults: f})
	c := e.session()
	c.Cmd("GROUP %s", bigGroup)
	expectOver(t, c, 1, 3, 1, 2, 3) // the first OVER
	c.Cmd("GROUP alt.other")
	expectOver(t, c, 1, 1, 1) // the second OVER gets 480
	c.Cmd("QUIT")
	if n := e.Upstream.Count("AUTHINFO"); n < 4 {
		t.Errorf("upstream got %d AUTHINFO lines, want a second login", n)
	}
}

// TestUpstreamLoginAgainClosed: the news server asks for the login again
// (480 to a GROUP) and closes the connection when NewsCache sends its
// AUTHINFO USER. NewsCache connects again, and connect() logs in; then it
// sent the AUTHINFO USER once more on the logged-in connection, got 502
// (a server that allows one login, as NewsCache does), and the GROUP
// failed (403) although the new connection was fine. Now the new
// connection's login counts: the GROUP is sent again and gets 211.
func TestUpstreamLoginAgainClosed(t *testing.T) {
	e := newEnv(t)
	e.ServerLines = "    User tester\n    Password secret\n    Retries 2"
	var asked atomic.Bool
	upstreamWith(t, e, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
		c.WriteLines("200 fake ready")
		authed := false
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			low := strings.ToLower(line)
			switch {
			case low == "mode reader":
				c.WriteLines("200 reader")
			case low == "authinfo user tester":
				if asked.Load() && c.ID() == 1 {
					return // closed during the login again
				}
				if authed {
					c.WriteLines("502 already authenticated")
					continue
				}
				c.WriteLines("381 password required")
			case low == "authinfo pass secret":
				authed = true
				c.WriteLines("281 authentication accepted")
			case low == "list overview.fmt":
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case low == "group test.alpha":
				c.WriteLines("211 1 1 1 test.alpha")
			case low == "group test.beta":
				if asked.CompareAndSwap(false, true) {
					authed = false // the login timed out
					c.WriteLines("480 authentication required")
					continue
				}
				c.WriteLines("211 1 1 1 test.beta")
			case low == "quit":
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("500 what")
			}
		}
	}})
	c := e.session()
	c.Deadline = 30 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP test.alpha: %q", line)
	}
	if code, line := c.Cmd("GROUP test.beta"); code != 211 {
		t.Errorf("GROUP test.beta with the connection closed during the login again: %q, want 211", line)
	}
	if n := e.Upstream.Accepted(); n != 2 {
		t.Errorf("%d connections to the news server, want 2", n)
	}
	c.Cmd("QUIT")
}

// TestUpstreamStalledArticle: an upstream that stops answering in the
// middle of a session (here: no reply to ARTICLE) is given up after the
// server's ReadTimeout. There was no read timeout at all: the session
// waited for good while it held the group's lock, and another session
// that needed the group (fetching overview records) hung too.
func TestUpstreamStalledArticle(t *testing.T) {
	t.Run("plain", func(t *testing.T) { testUpstreamStalledArticle(t, false) })
	t.Run("TLS", func(t *testing.T) { testUpstreamStalledArticle(t, true) })
}

func testUpstreamStalledArticle(t *testing.T, useTLS bool) {
	e := newEnv(t)
	if useTLS {
		requireTLS(t, e.Bin)
	}
	e.addArticles("test.alpha", 3)
	e.ServerLines = "    ReadTimeout 2\n    Retries 2"
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Delay: map[string]time.Duration{"ARTICLE": time.Minute},
	}})
	if useTLS {
		// through GnuTLS, whose reads retried GNUTLS_E_AGAIN for ever
		ca := newTestCA(t, e.Dir)
		p := newTLSProxy(t, e.Upstream.Addr(), ca.serverCert(t, []string{"localhost"}, validFrom, validUntil), false, false)
		e.ServerHost = "localhost"
		e.ServerPort = p.port()
		e.ServerOptions = "ssl"
		e.ServerLines += "\n    TLSCAFile " + ca.file
	}
	e.standalone()
	a := e.dial()
	a.Deadline = 30 * time.Second
	if code, line := a.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("A: GROUP: %q", line)
	}
	done := make(chan string, 1)
	go func() {
		_, line, err := a.TryCmd("ARTICLE 1")
		if err != nil {
			line = err.Error()
		}
		done <- line
	}()
	time.Sleep(500 * time.Millisecond)
	b := e.dial()
	b.Deadline = 20 * time.Second
	if code, line := b.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("B: GROUP: %q", line)
	}
	if code, line := b.Cmd("XOVER 1-3"); code != 224 {
		t.Fatalf("B: XOVER: %q, want 224 (not blocked by A's stalled fetch)", line)
	}
	b.ReadDotLines()
	select {
	case line := <-done:
		if !strings.HasPrefix(line, "403 ") {
			t.Errorf("A: ARTICLE 1: %q, want 403 (the upstream never answered)", line)
		}
		t.Logf("A: ARTICLE 1 -> %q", line)
	case <-time.After(30 * time.Second):
		t.Fatal("A: ARTICLE 1 got no reply within 30 s")
	}
}

// TestUpstreamStalledActive: an upstream that stalls in the middle of the
// active list. The session that asked holds the active list's lock while
// it reads; without a read timeout every new session then hung before the
// greeting, and the whole cache was down until a restart.
func TestUpstreamStalledActive(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.addArticles("test.beta", 1)
	e.ServerLines = "    ReadTimeout 2\n    Retries 2"
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		LineDelay: map[string]time.Duration{"LIST": time.Minute},
	}})
	e.standalone()
	a := e.dial()
	a.Deadline = 40 * time.Second
	done := make(chan struct{})
	go func() {
		defer close(done)
		if code, _, err := a.TryCmd("LIST"); err == nil && code == 215 {
			a.TryReadDotLines()
		}
	}()
	time.Sleep(500 * time.Millisecond)
	c, err := client.TryDial(e.Listen, 30*time.Second)
	if err != nil {
		t.Fatalf("second session: no greeting within 30 s: %v", err)
	}
	c = c.WithTB(t)
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Errorf("second session: DATE: %q, want 111", line)
	}
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		t.Error("the session reading the stalled active list didn't end")
	}
}

// resetProxy resets the first connection that actually sends prefix. The
// test releases it after reading the reply, then waits for the reset itself.
func resetProxy(t *testing.T, upstream, prefix string) (string, func(), <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var triggered atomic.Bool
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	done := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				up, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(c, up)
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					io.WriteString(up, line)
					if strings.HasPrefix(strings.ToLower(line), prefix) && triggered.CompareAndSwap(false, true) {
						<-release
						if err := c.(*net.TCPConn).SetLinger(0); err != nil {
							done <- err
							return
						}
						done <- c.Close()
						return
					}
				}
			}(c)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port, unblock, done
}

// TestUpstreamClosedNoDiscontinue: the upstream resets the connection in
// the middle of a session; NewsCache opens a new one and the client goes
// on. Writing to the reset connection raised SIGPIPE, which NewsCache took
// for a termination signal: the client's next command got "400 ...
// service discontinued" and the session ended.
func TestUpstreamClosedNoDiscontinue(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	// as a daemon: the upstream resets its connection after GROUP; the
	// next command NewsCache writes there fails
	e.ServerHost = "127.0.0.1"
	var release func()
	var resetDone <-chan error
	e.ServerPort, release, resetDone = resetProxy(t, e.Upstream.Addr(), "group")
	defer release()
	e.standalone()
	c := e.dial()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	release()
	select {
	case err := <-resetDone:
		if err != nil {
			t.Fatalf("proxy reset: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not reset the GROUP connection")
	}
	for n := 1; n <= 2; n++ {
		code, line := c.Cmd("ARTICLE %d", n)
		if code != 220 {
			t.Fatalf("ARTICLE %d: %q", n, line)
		}
		c.ReadDotLines()
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Fatalf("DATE after the upstream reset its connection: %q, want 111", line)
	}
}

// TestUpstreamConnectRefusals: refusals of the commands NewsCache sends
// while it sets up a connection. LIST OVERVIEW.FMT answered with 503 (INN
// for data it doesn't keep) or 400 made issue() reconnect from inside
// connect(), which sent it again: thousands of upstream connections, then
// a stack overflow (SIGSEGV). Answered with 500 (old servers), issue()
// threw: the fallback to the standard overview format never ran and the
// first command of every session failed (GROUP 411). A 400 or 503 to LIST
// OVERVIEW.FMT is a refusal of that optional command: the standard
// format, on the same connection.
func TestUpstreamConnectRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		resp string
	}{
		// (OverrideLine keys are the line as the fake server
		// normalises it: the command upper-cased, the arguments as
		// NewsCache sends them; "list overview.fmt" never matched, so
		// these cases ran without their refusal)
		{"overview.fmt 503", "LIST overview.fmt", "503 Not supported"},
		{"overview.fmt 500", "LIST overview.fmt", "500 What?"},
		{"overview.fmt 400", "LIST overview.fmt", "400 Not now"},
		{"mode reader 503", "MODE reader", "503 Not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 3)
			upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
				OverrideLine: map[string][]string{tc.line: {tc.resp}},
			}})
			c := e.session()
			c.Deadline = 20 * time.Second
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q, want 211", line)
			}
			if code, line := c.Cmd("XOVER 1-3"); code != 224 {
				t.Fatalf("XOVER: %q, want 224", line)
			} else if lines := c.ReadDotLines(); len(lines) != 3 {
				t.Errorf("XOVER: %d records, want 3", len(lines))
			}
			if n := e.Upstream.Count("MODE"); n > 5 {
				t.Errorf("%d upstream connections (MODE READER), want a few at most", n)
			}
			// (the server keeps the connection open after each of these
			// replies, and none of them is taken for a close)
			if n := e.Upstream.Accepted(); n != 1 {
				t.Errorf("%d upstream connections, want 1", n)
			}
			// the refusal was sent: NewsCache sent the line of its key
			refused := false
			for _, l := range e.Upstream.Lines() {
				if f := strings.Fields(l); len(f) > 0 {
					f[0] = strings.ToUpper(f[0])
					refused = refused || strings.Join(f, " ") == tc.line
				}
			}
			if !refused {
				t.Errorf("no %q reached the server: the refusal was never sent", tc.line)
			}
		})
	}
}

// TestUpstreamReconnectGroupRefused: after a broken connection, connect()
// selects the client's group again. That GROUP was sent after connect()'s
// guard (#94) was off, so a 400 or a close at it made issue() reconnect
// from inside connect(), whose GROUP reconnected again: thousands of
// upstream connections, then a stack overflow (SIGSEGV), and the client
// got no reply. Now the failed GROUP fails that connection attempt, the
// command gets an error reply after at most Retries attempts, and the
// session goes on. A 411 there (the group is gone) keeps the new
// connection and doesn't count as a failed connect: with ConnectBackoff,
// the next command for another group still reaches the server.
func TestUpstreamReconnectGroupRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string // "" = close the connection at GROUP
	}{
		{"close", ""},
		{"400", "400 Service temporarily unavailable"},
		{"411", "411 No such group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.ServerLines = "    Retries 2"
			if tc.reply == "411 No such group" {
				// (with a backoff, the nested connect() of the old
				// code stopped at once: only the 411 case uses it)
				e.ServerLines += "\n    ConnectBackoff 60"
			}
			e.Upstream = fakeserver.New(t, fakeserver.Options{Handler: func(c *fakeserver.Conn) {
				for {
					line, err := c.ReadLine()
					if err != nil {
						return
					}
					fields := strings.Fields(strings.ToUpper(line))
					if len(fields) == 0 {
						return
					}
					var out []string
					switch fields[0] {
					case "MODE":
						out = []string{"200 reader ready"}
					case "LIST":
						if len(fields) > 1 && fields[1] == "OVERVIEW.FMT" {
							out = []string{"215 format", "Subject:", "From:", "Date:",
								"Message-ID:", "References:", "Bytes:", "Lines:", "Xref:full", "."}
						} else {
							out = []string{"215 list", "test.alpha 10 1 y", "test.beta 10 1 y", "."}
						}
					case "GROUP":
						switch {
						case len(fields) > 1 && fields[1] == "TEST.BETA":
							out = []string{"211 10 1 10 test.beta"}
						case c.ID() == 1:
							out = []string{"211 10 1 10 test.alpha"}
						case tc.reply != "":
							out = []string{tc.reply}
						default:
							return
						}
					case "QUIT":
						_ = c.WriteLines("205 bye")
						return
					default:
						// ARTICLE etc.: the first connection breaks
						if c.ID() == 1 {
							return
						}
						out = []string{"412 No newsgroup selected"}
					}
					if c.WriteLines(out...) != nil {
						return
					}
				}
			}})
			c := e.session()
			c.Deadline = 30 * time.Second
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q, want 211", line)
			}
			if code, line := c.Cmd("ARTICLE 1"); code < 400 {
				t.Fatalf("ARTICLE with the news server failing: %q, want an error reply", line)
			}
			if code, line := c.Cmd("DATE"); code != 111 {
				t.Fatalf("DATE after the failed ARTICLE: %q, want 111", line)
			}
			if n := e.Upstream.Accepted(); n > 6 {
				t.Errorf("%d upstream connections, want a few at most (Retries 2)", n)
			}
			if tc.reply == "411 No such group" {
				if code, line := c.Cmd("GROUP test.beta"); code != 211 {
					t.Errorf("GROUP test.beta after the 411: %q, want 211 (no backoff)", line)
				}
			}
		})
	}
}

// TestUpstreamReconnectOtherCommand: the news server closed the connection
// and no longer has the session's group. The 411 to the GROUP of the new
// connection's set-up was the answer to whatever command came next.
func TestUpstreamReconnectOtherCommand(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		code int
	}{
		{"GROUP test.beta", 211},
		{"ARTICLE <test-beta.1@upstream.test>", 220},
		{"POST", 240},
		{"ARTICLE 2", 423}, // (the group is gone)
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			e := newEnv(t)
			// (0: when a second passes, ARTICLE 2 asks for the group's
			// numbers first, and its answer is 412, not 423)
			e.GroupTimeout = 3600
			e.addArticles("test.beta", 2)
			before := fakeserver.NewStore()
			before.AddGroup("test.alpha", "gone on the second connection")
			before.AddArticle("test.alpha", groupArticle("test.alpha", 2, []string{"body"}))
			// The first connection has test.alpha, and ends at the
			// command after lost is set.
			var lost atomic.Bool
			first := fakeserver.StoreHandler(before, fakeserver.StoreOptions{
				BeforeReply: func(c *fakeserver.Conn, _, _, _ string) {
					if lost.Load() {
						c.Raw().Close()
					}
				}})
			later := fakeserver.StoreHandler(e.Store, fakeserver.StoreOptions{})
			e.Upstream = fakeserver.New(t, fakeserver.Options{Handler: func(c *fakeserver.Conn) {
				if c.ID() == 1 {
					first(c)
				} else {
					later(c)
				}
			}})
			c := e.session()
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP test.alpha: %q", line)
			}
			lost.Store(true)
			code, line := c.Cmd("%s", tc.cmd)
			if code == 340 {
				if err := c.Send("From: a@b.test\r\nSubject: s\r\nNewsgroups: test.beta\r\n" +
					"Message-ID: <reconnect.post@client.test>\r\n\r\nbody\r\n.\r\n"); err != nil {
					t.Fatal(err)
				}
				var err error
				if code, line, err = c.ReadStatus(); err != nil {
					t.Fatal(err)
				}
				if n := len(e.Store.Posted()); n != 1 {
					t.Errorf("%d articles posted, want 1", n)
				}
			}
			if code != tc.code {
				t.Errorf("%s after the lost connection: %q, want %d", tc.cmd, line, tc.code)
			}
			if code == 220 {
				c.ReadDotLines()
			}
			if n := e.Upstream.Accepted(); n != 2 {
				t.Errorf("%d upstream connections, want 2 (one lost)", n)
			}
			c.Cmd("QUIT")
		})
	}
}

// TestPostPostingHost: a daemon (not inetd) puts the client's host in
// X-NNTP-Posting-Host with Article::setfield, which replaced only the
// first such header (a forged second one stayed), took the next header
// along when the client's was empty (here Newsgroups: the post was
// refused), and read past the end of the article when the header had a
// blank continuation line at the end (AddressSanitizer).
func TestPostPostingHost(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.standalone()
	for _, tc := range []struct {
		name, head string
		body       bool
	}{
		{"empty", "X-NNTP-Posting-Host:\r\nNewsgroups: test.alpha\r\n", true},
		{"two", "Newsgroups: test.alpha\r\nX-NNTP-Posting-Host: one\r\n" +
			"X-NNTP-Posting-Host: forged.example\r\n", true},
		{"folded-last", "Newsgroups: test.alpha\r\nX-NNTP-Posting-Host: x\r\n \r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(e.Upstream.Articles())
			c := e.dial()
			c.Strict = false
			if code, line := c.Cmd("POST"); code != 340 {
				t.Fatalf("POST: %q", line)
			}
			art := "From: a@b.test\r\nSubject: s\r\nMessage-ID: <host." + tc.name + "@client.test>\r\n" + tc.head
			if tc.body {
				art += "\r\nbody\r\n"
			}
			c.Send(art + ".\r\n")
			code, line, err := c.ReadStatus()
			if err != nil {
				t.Fatalf("POST: no reply: %v", err)
			}
			if tc.body && code != 240 {
				t.Errorf("POST: %q, want 240", line)
			}
			if code, line, err := c.TryCmd("DATE"); err != nil || code != 111 {
				t.Errorf("DATE after POST: %d %q %v", code, line, err)
			}
			c.TryCmd("QUIT")
			posted := e.Upstream.Articles()
			if len(posted) == before {
				if tc.body {
					t.Errorf("nothing reached the upstream")
				}
				return
			}
			var hosts []string
			newsgroups := false
			for _, l := range posted[len(posted)-1] {
				if l == "" {
					break
				}
				if strings.HasPrefix(strings.ToLower(l), "x-nntp-posting-host:") {
					hosts = append(hosts, l)
				}
				newsgroups = newsgroups || strings.HasPrefix(l, "Newsgroups: test.alpha")
			}
			if len(hosts) != 1 || strings.Contains(hosts[0], "forged") ||
				strings.TrimSpace(strings.TrimPrefix(hosts[0], "X-NNTP-Posting-Host:")) == "" {
				t.Errorf("X-NNTP-Posting-Host headers upstream: %q, want one with the client's host", hosts)
			}
			if !newsgroups {
				t.Errorf("the article upstream lost its Newsgroups header: %q", posted[len(posted)-1])
			}
		})
	}
}

// TestPostPostingHostLinear: the client's X-NNTP-Posting-Host headers
// were removed one at a time, and each removal scanned the head from its
// start (has_field, then setfield) and moved everything behind the
// header. One POST at MaxPostSize with 40,000 of them behind 1 MiB of
// other header text cost about 8*10^10 byte steps in the session's
// process (tens of seconds to minutes of CPU, no news server needed);
// removed in one pass it is well under a second (74 ms measured for the
// whole POST, transfer included). The article reaches the
// upstream with exactly the generated header, at the end of the head,
// and every other byte as the client sent it: the other headers (folded
// ones and look-alike names too), their order, and the body, which has
// a line that looks like the header.
func TestPostPostingHostLinear(t *testing.T) {
	const maxPost = 2 << 20
	const cycles = 10000 // 4 headers each
	const limit = 5 * time.Second
	e := newEnv(t)
	e.Extra = fmt.Sprintf("MaxPostSize %d", maxPost)
	e.addArticles("test.alpha", 1)
	e.standalone()

	var art, kept strings.Builder
	keep := func(s string) {
		art.WriteString(s)
		kept.WriteString(s)
	}
	keep("Message-ID: <posting-host-linear@client.test>\r\n")
	keep("From: Poster <poster@client.test>\r\n")
	keep("Newsgroups: test.alpha\r\n")
	keep("Subject: many X-NNTP-Posting-Host headers\r\n")
	// 1 MiB of one folded header (lines of 1024 bytes) in front of them
	keep("X-Pad: start\r\n")
	pad := "\t" + strings.Repeat("p", 1021) + "\r\n"
	for i := 0; i < 1024; i++ {
		keep(pad)
	}
	for i := 0; i < cycles; i++ {
		if i%1000 == 500 {
			keep(fmt.Sprintf("X-Keep-%d: between them\r\n", i))
			keep("X-NNTP-Posting-Hostile: another header\r\n")
			keep("X-NNTP-Posting-Host-2: another header\r\n")
		}
		art.WriteString("X-NNTP-Posting-Host: a\r\n")
		art.WriteString("x-nntp-posting-host: b\r\n")
		art.WriteString("X-Nntp-Posting-Host: c\r\n\td\r\n")
		art.WriteString("X-NNTP-POSTING-HOST:e\r\n")
	}
	keep("Organization: after them\r\n")
	head := kept.String()
	body := "\r\nbody line\r\nX-NNTP-Posting-Host: in the body\r\n..dot\r\n"
	art.WriteString(body)
	text := art.String()
	if len(text) > maxPost || len(text) < maxPost*9/10 {
		t.Fatalf("test article has %d bytes, want just under MaxPostSize %d", len(text), maxPost)
	}

	c := e.dial()
	// long enough for the quadratic removal to finish, so that its
	// time shows in the error
	c.Deadline = 3 * time.Minute
	if code, line := c.Cmd("POST"); code != 340 {
		t.Fatalf("POST: %q", line)
	}
	start := time.Now()
	if err := c.Send(text + ".\r\n"); err != nil {
		t.Fatal(err)
	}
	code, line, err := c.ReadStatus()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("POST with %d X-NNTP-Posting-Host headers: no reply after %v: %v", 4*cycles, elapsed, err)
	}
	if code != 240 {
		t.Fatalf("POST with %d X-NNTP-Posting-Host headers: %q, want 240", 4*cycles, line)
	}
	t.Logf("POST of %d bytes with %d X-NNTP-Posting-Host headers: 240 after %v", len(text), 4*cycles, elapsed)
	if elapsed > limit {
		t.Errorf("POST with %d X-NNTP-Posting-Host headers took %v, want under %v (linear: well under a second)",
			4*cycles, elapsed, limit)
	}
	c.TryCmd("QUIT")

	raw := e.Upstream.ArticlesRaw()
	if len(raw) != 1 {
		t.Fatalf("upstream received %d articles, want 1", len(raw))
	}
	got := string(raw[0])
	if !strings.HasPrefix(got, head) {
		i := 0
		for i < len(got) && i < len(head) && got[i] == head[i] {
			i++
		}
		t.Fatalf("head upstream differs at byte %d of %d: %q, want %q", i, len(got),
			got[i:min(len(got), i+80)], head[i:min(len(head), i+80)])
	}
	gen, after, _ := strings.Cut(got[len(head):], "\r\n")
	if host, ok := strings.CutPrefix(gen, "X-NNTP-Posting-Host: "); !ok || host == "" ||
		strings.ContainsAny(host, " \t") {
		t.Errorf("after the other headers %q, want the one generated X-NNTP-Posting-Host header", gen[:min(len(gen), 200)])
	}
	if after != body {
		t.Errorf("rest of the article upstream %q, want the empty line and the body %q",
			after[:min(len(after), 200)], body)
	}
}

// TestUpstreamCutOffArticle: the upstream closes the connection in the
// middle of an article. The client must not get the cut-off article as if
// it were complete, and it must not be stored: the next request goes
// upstream again. It was served with a "." after the last full line and
// kept in the spool for good.
func TestUpstreamCutOffArticle(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 2)
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		// the status line, 5 header lines, the blank line and 2 of the 3
		// body lines; then the connection closes, without the "."
		DropInMultiline: map[string]int{"ARTICLE": 9},
	}})
	c := e.session()
	c.Deadline = 20 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	if code, line := c.Cmd("ARTICLE 1"); code == 220 {
		lines := c.ReadDotLines()
		t.Errorf("ARTICLE 1 cut off by the upstream: %q with %d lines %q, want an error", line, len(lines), lines)
	} else {
		t.Logf("ARTICLE 1 cut off by the upstream: %q", line)
	}
	before := e.Upstream.Count("ARTICLE")
	c2 := e.session()
	c2.Deadline = 20 * time.Second
	c2.Cmd("GROUP test.alpha")
	if code, _ := c2.Cmd("ARTICLE 1"); code == 220 {
		c2.ReadDotLines()
	}
	if after := e.Upstream.Count("ARTICLE"); after == before {
		t.Errorf("the second ARTICLE 1 didn't go upstream: the cut-off article was stored")
	}
}

// TestUpstreamLongCommand: the commands to the upstream were built in fixed
// buffers, which cut a long message-ID off together with the CRLF.
// The upstream waited for the end of the line and the session for the reply,
// until ReadTimeout (default 300 s).
func TestUpstreamLongCommand(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	c := e.session()
	c.Deadline = 15 * time.Second

	// The largest RFC 5536 message-ID must be sent in full.
	id := "<" + strings.Repeat("a", 241) + "@x.test>"
	if len(id) != 250 {
		t.Fatalf("fixture length: %d, want 250", len(id))
	}
	code, line, err := c.TryCmd("ARTICLE %s", id)
	if err != nil {
		t.Fatalf("ARTICLE <%d characters>: %v", len(id), err)
	}
	if code != 430 && code != 501 {
		t.Errorf("ARTICLE <%d characters>: %q, want 430 or 501", len(id), line)
	}
	if code == 430 && !containsLine(e.Upstream.Lines(), "article "+id) {
		t.Errorf("the upstream didn't get the whole ARTICLE command")
	}
	for _, command := range e.Upstream.Lines() {
		if strings.HasPrefix(strings.ToLower(command), "article ") && command != "article "+id {
			t.Errorf("upstream received a truncated or unexpected ARTICLE command: %q", command)
		}
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Fatalf("DATE after long ARTICLE: %q", line)
	}

	id = "<" + strings.Repeat("p", 241) + "@x.test>"
	if code, line := c.Cmd("POST"); code != 340 {
		t.Fatalf("POST: %q", line)
	}
	if err := c.Send("Newsgroups: test.alpha\r\nFrom: client@newscache.test\r\n" +
		"Subject: long message-id\r\nMessage-ID: " + id + "\r\n\r\nhello\r\n.\r\n"); err != nil {
		t.Fatal(err)
	}
	code, line, err = c.ReadStatus()
	if err != nil {
		t.Fatalf("POST with a Message-ID of %d characters: %v", len(id), err)
	}
	if code != 240 {
		t.Errorf("POST with a Message-ID of %d characters: %q, want 240", len(id), line)
	}
	if !containsLine(e.Upstream.Lines(), "stat "+id) {
		t.Errorf("the upstream didn't get the whole STAT command")
	}
}

// Invalid client IDs must be rejected before a spool lookup or upstream
// command; a rejection must leave the NNTP session in step.
func TestClientMessageIDValidation(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	c := e.session()
	tooLong := "<" + strings.Repeat("a", 242) + "@x.test>" // 251 octets
	if len(tooLong) != 251 {
		t.Fatalf("fixture length %d, want 251", len(tooLong))
	}
	badIDs := []string{tooLong, "<>", "<a>b@c>", "<id@x", "id@x>", "12@x>",
		"<id@x>extra", "<id@x>\x00extra", "<id@x\x7f>"}
	commands := []string{"ARTICLE %s", "HEAD %s", "BODY %s", "STAT %s", "OVER %s",
		"XOVER %s", "HDR subject %s", "XHDR subject %s", "XPAT subject %s *"}
	for _, selected := range []bool{false, true} {
		if selected {
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
		}
		before := len(e.Upstream.Lines())
		for _, id := range badIDs {
			for _, command := range commands {
				code, line := c.Cmd(command, id)
				if code == 220 || code == 221 || code == 222 || code == 224 || code == 225 {
					c.ReadDotLines()
				}
				if code != 501 {
					t.Errorf("selected=%v %s ID length %d: %q, want 501", selected, command, len(id), line)
				}
			}
		}
		if got := e.Upstream.Lines(); len(got) != before {
			t.Errorf("selected=%v invalid IDs reached upstream: %q", selected, got[before:])
		}
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Errorf("DATE after invalid IDs: %q, want 111", line)
	}
}

// An EOF without a newline leaves gcount without a delimiter; the last
// byte can itself be the NUL that must be rejected.
func TestClientNULAtEOF(t *testing.T) {
	e := newEnv(t)
	e.standalone()
	conn, err := net.DialTimeout("tcp", e.Listen, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(conn)
	if greeting, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(greeting, "200 ") {
		t.Fatalf("greeting: %q %v", greeting, err)
	}
	if _, err := io.WriteString(conn, "ARTICLE <x@y>\x00"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, "501 ") {
		t.Fatalf("NUL at EOF: %q %v, want 501", line, err)
	}
}

func TestPostMessageIDValidation(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	c := e.session()
	tooLong := "<" + strings.Repeat("p", 242) + "@x.test>"
	for _, header := range []string{
		"Message-ID: " + tooLong + "\r\n",
		"Message-ID: <no-at>\r\n",
		"Message-ID: \r\n",
		"Message-ID: <a@b@c>\r\n",
		"Message-ID: <a..b@c>\r\n",
		"Message-ID: <\"quoted\"@x>\r\n",
		"Message-ID: <a@b>extra\r\n",
		"Message-ID: <a@b>\x00extra\r\n",
		"Message-ID: <valid@host>\r\nMessage-ID: <no-at>\r\n",
		"Message-ID: <valid@host>\r\nMessage-ID: <valid2@host>\r\n",
	} {
		before := len(e.Upstream.Lines())
		if code, line := c.Cmd("POST"); code != 340 {
			t.Fatalf("POST: %q", line)
		}
		if err := c.Send("Newsgroups: test.alpha\r\nFrom: client@x.test\r\n" +
			"Subject: bad id\r\n" + header + "\r\nbody\r\n.\r\n"); err != nil {
			t.Fatal(err)
		}
		code, line, err := c.ReadStatus()
		if err != nil || code != 441 || !strings.Contains(strings.ToLower(line), "message-id") {
			t.Errorf("POST header %q: %q %v, want 441 with Message-ID reason", header, line, err)
		}
		if got := e.Upstream.Lines(); len(got) != before {
			t.Errorf("invalid POST reached upstream: %q", got[before:])
		}
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Errorf("DATE after invalid posts: %q, want 111", line)
	}
}

// Invalid IDs received from an upstream are still cached and readable by
// article number; only a client request by such an ID is refused.
func TestUpstreamLongMessageIDByNumber(t *testing.T) {
	e := historyEnv(t)
	e.GroupTimeout = 3600
	id := "<" + strings.Repeat("u", 242) + "@x.test>"
	e.Store.AddGroup("test.longid", "long upstream id")
	a := groupArticle("test.longid", 1, []string{"long-id body"})
	a.MessageID = id
	e.Store.AddArticle("test.longid", a)
	for n := 0; n < 2; n++ {
		c := e.session()
		if code, line := c.Cmd("GROUP test.longid"); code != 211 {
			t.Fatalf("GROUP: %q", line)
		}
		if code, line := c.Cmd("ARTICLE 1"); code != 220 {
			t.Fatalf("ARTICLE by number, session %d: %q", n, line)
		}
		if lines := c.ReadDotLines(); !containsLine(lines, "long-id body") {
			t.Errorf("ARTICLE by number, session %d: %q", n, lines)
		}
		if code, line := c.Cmd("ARTICLE %s", id); code != 501 {
			t.Errorf("ARTICLE by long ID, session %d: %q, want 501", n, line)
			if code == 220 {
				c.ReadDotLines()
			}
		}
		c.Cmd("QUIT")
	}
	if n := e.Upstream.Count("ARTICLE"); n != 1 {
		t.Errorf("upstream received %d ARTICLE requests, want one initial fetch", n)
	}
}

// TestUpstreamCutOffActive: the upstream closes the connection in the
// middle of the active list (LIST ACTIVE <pattern>, which NewsCache sends
// by default). The cut-off list must not count as complete: it is retried
// after the shorter of the active TTL and the incomplete-list retry period.
// NVActiveDB::read stopped at the end of the
// input and set the list's time as after a full list, so the missing
// groups stayed missing until Timeouts ran out (#95 checked only the
// "list active" branch).
func TestUpstreamCutOffActive(t *testing.T) {
	e := newEnv(t)
	e.Extra = "Timeouts 1 3600"
	for i := 1; i <= 40; i++ {
		e.Store.AddGroup(fmt.Sprintf("test.g%02d", i), "g")
	}
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		DropInMultiline: map[string]int{"LIST": 21},
	}})
	c := e.session()
	c.Deadline = 20 * time.Second
	if code, line := c.Cmd("LIST ACTIVE"); code == 215 {
		c.ReadDotLines()
	} else {
		t.Logf("LIST ACTIVE: %q", line)
	}
	c.Cmd("QUIT")
	// (LIST alone counts LIST OVERVIEW.FMT of every connection too)
	lists := func() int {
		n := 0
		for _, l := range e.Upstream.Lines() {
			if strings.HasPrefix(strings.ToUpper(l), "LIST ACTIVE") {
				n++
			}
		}
		return n
	}
	before := lists()
	// The normal one-second TTL is shorter than the retry interval and
	// must not be extended. Allow for the timestamp's one-second resolution.
	time.Sleep(2 * time.Second)
	c2 := e.session()
	c2.Deadline = 20 * time.Second
	if code, _ := c2.Cmd("LIST ACTIVE"); code == 215 {
		c2.ReadDotLines()
	}
	c2.Cmd("QUIT")
	if after := lists(); after == before {
		t.Errorf("the second LIST ACTIVE didn't go upstream: the cut-off active list was taken as complete")
	}
}

// An upstream article with a NUL byte, or a CR without LF (RFC 5536
// allows neither). Before, a CR in a header in front of Xref made the
// article unreadable (423 although the upstream has it), and after Xref,
// or a NUL anywhere in a small article, the article was stored and the
// next read took the group's database for damaged: it was moved to
// .db.bad and every cached article of the group was gone, at every read.
// A CR in the body went to clients as it came, so a reader that ends a
// line at a CR saw the article end and a status line chosen by the news
// server ("cr-dot-body"). Now such a byte becomes a space.
func TestUpstreamArticleNULAndCR(t *testing.T) {
	for _, tc := range []struct {
		name, junk string
		after      bool // the bad header after Message-ID and Xref
		body       bool // the junk in the body
	}{
		{"cr-header", "\r", false, false},
		{"nul-header", "\x00", false, false},
		{"cr-header-after-xref", "\r", true, false},
		{"nul-header-after-xref", "\x00", true, false},
		{"nul-body", "\x00", false, true},
		{"cr-body", "\r", false, true},
		{"cr-dot-body", "\r.\r220 1 <fake@x> injected\r", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.Store.AddGroup("test.alpha", "x")
			id := "<junk.1@upstream.test>"
			junk := "X-Junk: a" + tc.junk + "b"
			h := []string{"From: poster@upstream.test", "Message-ID: " + id}
			if !tc.after && !tc.body {
				h = append(h, junk)
			}
			h = append(h, "Subject: s", "Newsgroups: test.alpha",
				"Xref: upstream.test test.alpha:1")
			if tc.after {
				h = append(h, junk)
			}
			body := []string{"body line"}
			if tc.body {
				body = append(body, "a"+tc.junk+"b")
			}
			e.Store.AddArticle("test.alpha", fakeserver.Article{Number: 1,
				MessageID: id, Headers: h, Body: body})

			read := func(c *client.Conn, what string) {
				t.Helper()
				code, line := c.Cmd("ARTICLE 1")
				if code != 220 {
					t.Errorf("%s ARTICLE 1: %q, want 220", what, line)
					return
				}
				text := strings.Join(c.ReadDotLines(), "\n")
				if strings.ContainsAny(text, "\r\x00") {
					t.Errorf("%s ARTICLE 1 has a NUL or a lone CR: %q", what, text)
				}
				want := strings.NewReplacer("\r", " ", "\x00", " ").Replace("a" + tc.junk + "b")
				if !strings.Contains(text, want) {
					t.Errorf("%s ARTICLE 1: no %q in %q", what, want, text)
				}
			}
			c := e.session()
			c.Strict = false
			c.Cmd("GROUP test.alpha")
			read(c, "first")
			read(c, "second")
			if code, line := c.Cmd("XOVER 1"); code != 224 {
				t.Errorf("XOVER 1: %q", line)
			} else if ov := c.ReadDotLines(); len(ov) != 1 {
				t.Errorf("XOVER 1: %q, want one record", ov)
			}
			c2 := e.session()
			c2.Strict = false
			c2.Cmd("GROUP test.alpha")
			read(c2, "next session's")
			if n := e.Upstream.Count("ARTICLE"); n != 1 {
				t.Errorf("the upstream got %d ARTICLE commands, want 1 (the rest from the spool)", n)
			}
			if m, _ := filepath.Glob(filepath.Join(e.Spool, "test", "alpha", "*.bad")); len(m) > 0 {
				t.Errorf("the group's database was taken for damaged: %v", m)
			}
		})
	}
}

// TestUpstreamArticleErrorNot423: when the upstream fails to send an
// article by number (here it closes the connection in the middle), the
// client must get 403 (an internal fault, RFC 3977 3.2.1), not "423 no
// such article": RNewsgroup::getarticle (not-cached) and
// CNewsgroup::retrievearticle turned every exception into "no such
// article", and some newsreaders then mark the article as gone. An
// article the upstream doesn't have is still 423.
func TestUpstreamArticleErrorNot423(t *testing.T) {
	for _, opts := range []string{"", "not-cached"} {
		t.Run("options "+firstNonEmpty(opts, "default"), func(t *testing.T) {
			e := newEnv(t)
			e.ServerOptions = opts
			e.addArticles("test.alpha", 3)
			e.Store.RemoveArticle("test.alpha", 2)
			upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
				DropInMultiline: map[string]int{"ARTICLE": 9},
			}})
			c := e.session()
			c.Deadline = 20 * time.Second
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
			code, line := c.Cmd("ARTICLE 1")
			if code == 220 {
				c.ReadDotLines()
			}
			if code != 403 {
				t.Errorf("ARTICLE 1 cut off by the upstream: %q, want 403", line)
			}
			if code, line := c.Cmd("ARTICLE 2"); code != 423 {
				t.Errorf("ARTICLE 2 (not on the upstream): %q, want 423", line)
			}
		})
	}
}

// TestUpstreamFault403: when the upstream fails while NewsCache fetches an
// article (it closes the connection in the middle, it doesn't answer
// within ReadTimeout, the article is larger than MaxArticleSize), every
// command that fetches the article answers 403, by number and by
// message-ID: RFC 3977 3.2.1 has 403 for "internal fault or problem
// preventing action being taken". They answered 503, RFC 977's "program
// fault", which RFC 3977 made "feature not supported". The session goes
// on after each of them.
func TestUpstreamFault403(t *testing.T) {
	all := []string{"ARTICLE 1", "HEAD 1", "BODY 1", "ARTICLE %s", "HEAD %s",
		"BODY %s", "STAT %s", "HDR Subject %s", "XHDR Subject %s", "XPAT Subject %s *"}
	for _, f := range []struct {
		name  string
		cmds  []string
		setup func(e *env) string // returns the message-ID of article 1
	}{
		{"cut off", all, func(e *env) string {
			ids := e.addArticles("test.alpha", 1)
			upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
				DropInMultiline: map[string]int{"ARTICLE": 3},
			}})
			return ids[0]
		}},
		{"too large", all, func(e *env) string {
			e.Extra = "MaxArticleSize 100000"
			e.Store.AddGroup("test.alpha", "test group")
			return addSizedArticle(e, "test.alpha", 1, 110000, 998)
		}},
		{"timeout", []string{"ARTICLE 1", "ARTICLE %s", "HDR Subject %s"}, func(e *env) string {
			ids := e.addArticles("test.alpha", 1)
			e.ServerLines = "    ReadTimeout 1\n    Retries 1"
			upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
				Delay: map[string]time.Duration{"ARTICLE": time.Minute},
			}})
			return ids[0]
		}},
	} {
		t.Run(f.name, func(t *testing.T) {
			e := newEnv(t)
			id := f.setup(e)
			c := e.session()
			c.Deadline = 30 * time.Second
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
			for _, cmd := range f.cmds {
				if strings.Contains(cmd, "%s") {
					cmd = fmt.Sprintf(cmd, id)
				}
				code, line := c.Cmd("%s", cmd)
				if code/100 == 2 && code != 223 {
					c.ReadDotLines()
				}
				if code != 403 {
					t.Errorf("%s: %q, want 403", cmd, line)
				}
				if code, line := c.Cmd("DATE"); code != 111 {
					t.Fatalf("DATE after %s: %q, want 111", cmd, line)
				}
			}
		})
	}
}

// TestUpstreamLowZero: an upstream that reports a low water mark of 0 for a
// group with articles (not RFC 3977, but sloppy servers do). NewsCache
// passes the 0 on, so newsreaders ask for "XOVER 0-3". In a group of a
// not-cached server, RNewsgroup::load(0) failed (there is no article 0)
// and the whole first chunk (0-9999) was skipped: the group looked empty.
func TestUpstreamLowZero(t *testing.T) {
	for _, opts := range []string{"", "not-cached"} {
		t.Run("options "+firstNonEmpty(opts, "default"), func(t *testing.T) {
			e := newEnv(t)
			e.ServerOptions = opts
			e.addArticles("test.alpha", 3)
			upstreamWith(t, e, fakeserver.Options{StoreOpts: fakeserver.StoreOptions{
				GroupNumbers: func(_ int, g fakeserver.Group) fakeserver.Group {
					g.Low = 0
					return g
				},
			}})
			c := e.session()
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q", line)
			} else {
				t.Logf("GROUP: %q", line)
			}
			expectOver(t, c, 0, 3, 1, 2, 3)
			if code, line := c.Cmd("XHDR Subject 0-3"); code != 221 {
				t.Errorf("XHDR Subject 0-3: %q, want 221", line)
			} else if lines := c.ReadDotLines(); len(lines) != 3 {
				t.Errorf("XHDR Subject 0-3: %q, want 3 lines", lines)
			}
		})
	}
}

// TestGroupUpstreamFault403: GROUP and LISTGROUP answered "411 no such
// news group" whenever the group's numbers couldn't be had, also when the
// news server couldn't be reached or answered GROUP with an error. 411
// tells the client that the group doesn't exist; a failure of the server
// is 403 (RFC 3977 3.2.1). A group the upstream doesn't have still gets
// 411, and a group the spool knows is still served from it while the
// upstream is down.
func TestGroupUpstreamFault403(t *testing.T) {
	_, deadPort, err := net.SplitHostPort(testkit.DeadAddr(t, "127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		name  string
		setup func(e *env)
	}{
		{"unreachable", func(e *env) {
			e.ServerHost = "127.0.0.1"
			e.ServerPort = deadPort
		}},
		{"error reply", func(e *env) {
			upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
				OverrideLine: map[string][]string{"GROUP test.alpha": {"403 Archive server temporarily offline"}},
			}})
		}},
	} {
		t.Run(f.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 3)
			f.setup(e)
			c := e.session()
			c.Deadline = 30 * time.Second
			for _, cmd := range []string{"GROUP test.alpha", "LISTGROUP test.alpha"} {
				code, line := c.Cmd("%s", cmd)
				if code == 211 && strings.HasPrefix(cmd, "LISTGROUP") {
					c.ReadDotLines()
				}
				if code != 403 {
					t.Errorf("%s with the upstream failing: %q, want 403", cmd, line)
				}
			}
			if code, line := c.Cmd("DATE"); code != 111 {
				t.Fatalf("DATE: %q, want 111", line)
			}
		})
	}

	t.Run("unchanged", func(t *testing.T) {
		e := newEnv(t)
		e.addArticles("test.alpha", 3)
		c := e.session()
		if code, line := c.Cmd("GROUP no.such.group"); code != 411 {
			t.Errorf("GROUP of a group the upstream doesn't have: %q, want 411", line)
		}
		if code, line := c.Cmd("LISTGROUP no.such.group"); code != 411 {
			if code == 211 {
				c.ReadDotLines()
			}
			t.Errorf("LISTGROUP of a group the upstream doesn't have: %q, want 411", line)
		}
		if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
			t.Fatalf("GROUP test.alpha: %q", line)
		}
		c.Cmd("QUIT")
		// known to the spool: its numbers from there, upstream or not
		e.ServerHost = "127.0.0.1"
		e.ServerPort = deadPort
		c = e.session()
		c.Deadline = 30 * time.Second
		if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
			t.Errorf("GROUP test.alpha (in the spool) with the upstream down: %q, want 211", line)
		}
	})
}

// TestUpstream503Reply: in RFC 3977, 503 is "feature not supported", a
// reply like any other. RServer::issue took it for a closed connection
// (old INN closed idle connections with "503 Timeout") and sent the
// command again on a new connection, up to Retries times, before it
// failed. Here the upstream answers OVER with 503: NewsCache must use
// XOVER instead, on the same connection, also over TLS (where only the
// TLS layer's records could make the socket look readable).
func TestUpstream503Reply(t *testing.T) {
	t.Run("plain", func(t *testing.T) { testUpstream503Reply(t, false) })
	t.Run("TLS", func(t *testing.T) { testUpstream503Reply(t, true) })
}

func testUpstream503Reply(t *testing.T, useTLS bool) {
	e := newEnv(t)
	if useTLS {
		requireTLS(t, e.Bin)
	}
	e.addArticles("test.alpha", 3)
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Override: map[string][]string{"OVER": {"503 Overview not available"}},
	}})
	if useTLS {
		ca := newTestCA(t, e.Dir)
		p := newTLSProxy(t, e.Upstream.Addr(), ca.serverCert(t, []string{"localhost"}, validFrom, validUntil), false, false)
		e.ServerHost = "localhost"
		e.ServerPort = p.port()
		e.ServerOptions = "ssl"
		e.ServerLines = "    TLSCAFile " + ca.file
	}
	c := e.session()
	c.Deadline = 30 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	expectOver(t, c, 1, 3, 1, 2, 3)
	if n := e.Upstream.Count("OVER"); n != 1 {
		t.Errorf("upstream got OVER %d times, want once", n)
	}
	if n := e.Upstream.Accepted(); n != 1 {
		t.Errorf("%d upstream connections, want 1", n)
	}
}

// noticeProxy sends an unsolicited notice on the first connection that
// actually sends prefix, after the test has consumed that command's reply.
func noticeProxy(t *testing.T, upstream, prefix, notice string) (string, func(), <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var triggered atomic.Bool
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	done := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				up, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(c, up)
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					io.WriteString(up, line)
					if strings.HasPrefix(strings.ToLower(line), prefix) && triggered.CompareAndSwap(false, true) {
						<-release
						if _, err := io.WriteString(c, notice+"\r\n"); err != nil {
							done <- err
							return
						}
						done <- c.Close()
						return
					}
				}
			}(c)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port, unblock, done
}

// TestUpstream503TimeoutClose: old INN closed an idle connection with
// "503 Timeout ..." (400 since RFC 3977). The next command NewsCache
// sends reads that line; since the connection is closed behind it,
// NewsCache must still connect again and send the command once more,
// although a 503 is a plain reply now (TestUpstream503Reply).
func TestUpstream503TimeoutClose(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	e.GroupTimeout = 3600 // no GROUP before the ARTICLE
	e.ServerHost = "127.0.0.1"
	var release func()
	var noticeDone <-chan error
	e.ServerPort, release, noticeDone = noticeProxy(t, e.Upstream.Addr(), "over",
		"503 Timeout after 1 seconds, closing connection")
	defer release()
	c := e.session()
	c.Deadline = 30 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	expectOver(t, c, 1, 3, 1, 2, 3)
	release()
	select {
	case err := <-noticeDone:
		if err != nil {
			t.Fatalf("proxy notice: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not send and close after OVER")
	}
	if code, line := c.Cmd("ARTICLE 2"); code != 220 {
		t.Fatalf("ARTICLE 2 after the upstream closed with 503: %q, want 220", line)
	}
	c.ReadDotLines()
	if n := e.Upstream.Accepted(); n != 2 {
		t.Errorf("%d upstream connections, want 2", n)
	}
}

// TestCurrentGroupGone412: when the current group no longer exists (here
// the upstream answers 411 to the GROUP that refreshes it), ARTICLE,
// STAT, NEXT, XOVER and LISTGROUP without a group answer 412, as RFC 3977
// says for "the currently selected newsgroup is invalid". They answered
// 411, which is the reply for a group named in the command; LISTGROUP
// with the name still gets 411.
func TestCurrentGroupGone412(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		OverrideLine: map[string][]string{"GROUP test.alpha": {"411 No such newsgroup"}},
		OverrideFrom: map[string]int{"GROUP": 2},
	}})
	c := e.session()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	// GroupTimeout 0: the next use asks the upstream again
	time.Sleep(1100 * time.Millisecond)
	for _, tc := range []struct {
		cmd  string
		want int
	}{
		{"ARTICLE 1", 412}, {"STAT 1", 412}, {"NEXT", 412}, {"XOVER 1-3", 412},
		{"LISTGROUP", 412}, {"LISTGROUP test.alpha", 411},
	} {
		code, line := c.Cmd("%s", tc.cmd)
		if code/10 == 22 || code == 211 {
			if code != 223 {
				c.ReadDotLines()
			}
		}
		if code != tc.want {
			t.Errorf("%s with the current group gone: %q, want %d", tc.cmd, line, tc.want)
		}
	}
}

func activeHandler(slow *atomic.Bool, lists *atomic.Int32) fakeserver.Options {
	delay := 5 * time.Second
	return fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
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
				c.WriteLines("215 order", "Subject:", "From:", "Date:",
					"Message-ID:", "References:", ":bytes",
					":lines", "Xref:full", ".")
			case strings.HasPrefix(low, "list active"):
				if slow != nil && slow.Load() {
					time.Sleep(delay)
				}
				lists.Add(1)
				c.WriteLines("215 list", "test.alpha 5 1 y", ".")
			case strings.HasPrefix(low, "group"):
				c.WriteLines("211 5 1 5 test.alpha")
			case strings.HasPrefix(low, "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("200 ok")
			}
		}
	}}
}

// During the first multi-server refresh, a partial list must not be marked
// fresh while the second server is still pending. Once the second server
// receives LIST ACTIVE it waits on a channel; no timing sets up the race.
func TestActiveFirstRefreshAcrossServers(t *testing.T) {
	t.Run("empty", func(t *testing.T) { activeFirstRefreshAcrossServers(t, false) })
	t.Run("group-first", func(t *testing.T) { activeFirstRefreshAcrossServers(t, true) })
}

func activeFirstRefreshAcrossServers(t *testing.T, groupFirst bool) {
	t.Helper()
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.ServerLines = "    Read test.alpha"
	e.Extra = "Timeouts 3600 3600"
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	second := fakeserver.New(t, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
		c.WriteLines("200 fake ready")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(strings.ToLower(line), "mode"):
				c.WriteLines("200 reader")
			case strings.HasPrefix(strings.ToLower(line), "list overview.fmt"):
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case strings.HasPrefix(strings.ToLower(line), "list active"):
				once.Do(func() { close(entered) })
				<-release
				c.WriteLines("215 list", "test.beta 1 1 y", ".")
			case strings.HasPrefix(strings.ToLower(line), "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("200 ok")
			}
		}
	}})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	defer open()
	e.ExtraServers = fmt.Sprintf("  Server %s %d {\n    Read test.beta\n    PostTo test.beta\n  }", second.Host(), second.Port())
	if groupFirst {
		// GROUP adds an individual record even though no list was fetched.
		c := e.session()
		if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
			t.Fatalf("GROUP before first list: %q", line)
		}
	}
	a, b := e.session(), e.session()
	aDone := make(chan struct{})
	go func() {
		defer close(aDone)
		if code, _ := a.Cmd("LIST ACTIVE"); code == 215 {
			a.ReadDotLines()
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("second upstream never reached LIST ACTIVE")
	}
	type result struct {
		code  int
		lines []string
	}
	bDone := make(chan result, 1)
	go func() {
		code, _ := b.Cmd("LIST ACTIVE")
		var lines []string
		if code == 215 {
			lines = b.ReadDotLines()
		}
		bDone <- result{code, lines}
	}()
	select {
	case got := <-bDone:
		if got.code != 215 || !containsPrefix(got.lines, "test.alpha ") ||
			!containsPrefix(got.lines, "test.beta ") {
			t.Errorf("second session served incomplete first refresh: code %d lines %q", got.code, got.lines)
		}
		open()
	case <-time.After(time.Second):
		open()
		select {
		case got := <-bDone:
			if got.code != 215 || !containsPrefix(got.lines, "test.alpha ") ||
				!containsPrefix(got.lines, "test.beta ") {
				t.Errorf("after first refresh: code %d lines %q", got.code, got.lines)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("second session did not finish after refresh was released")
		}
	}
	select {
	case <-aDone:
	case <-time.After(10 * time.Second):
		t.Fatal("first session did not finish after refresh was released")
	}
}

// Multiple Read patterns on one server are separate LIST ACTIVE replies,
// and the first one must not make the initial list appear complete.
func TestActiveFirstRefreshAcrossPatterns(t *testing.T) {
	e := newEnv(t)
	e.ServerLines = "    Read test.alpha,test.beta"
	e.Extra = "Timeouts 3600 3600"
	entered, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	defer open()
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
			case strings.HasPrefix(low, "list active test.alpha"):
				c.WriteLines("215 list", "test.alpha 1 1 y", ".")
			case strings.HasPrefix(low, "list active test.beta"):
				once.Do(func() { close(entered) })
				<-release
				c.WriteLines("215 list", "test.beta 1 1 y", ".")
			case strings.HasPrefix(low, "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("200 ok")
			}
		}
	}})
	first, second := e.session(), e.session()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		if code, _ := first.Cmd("LIST ACTIVE"); code == 215 {
			first.ReadDotLines()
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("second pattern did not reach upstream")
	}
	type answer struct {
		code  int
		lines []string
	}
	answers := make(chan answer, 1)
	go func() {
		code, _ := second.Cmd("LIST ACTIVE")
		var lines []string
		if code == 215 {
			lines = second.ReadDotLines()
		}
		answers <- answer{code, lines}
	}()
	select {
	case got := <-answers:
		if got.code != 215 || !containsPrefix(got.lines, "test.alpha ") || !containsPrefix(got.lines, "test.beta ") {
			t.Errorf("second session saw incomplete initial pattern list: code %d, %q", got.code, got.lines)
		}
		open()
	case <-time.After(time.Second):
		open()
		select {
		case got := <-answers:
			if got.code != 215 || !containsPrefix(got.lines, "test.alpha ") || !containsPrefix(got.lines, "test.beta ") {
				t.Errorf("after initial pattern refresh: code %d, %q", got.code, got.lines)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("second session did not finish after patterns were released")
		}
	}
	select {
	case <-firstDone:
	case <-time.After(10 * time.Second):
		t.Fatal("first session did not finish after patterns were released")
	}
}

// A killed or interrupted first fill must keep its pending marker. When
// the next session retries and reaches the second server, another reader
// must still wait rather than treat the first server's partial list as old.
func TestActiveFirstRefreshInterrupted(t *testing.T) {
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		t.Run(signal.String(), func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			e.ServerLines = "    Read test.alpha"
			e.Extra = "Timeouts 3600 3600"
			entered := make(chan int, 4)
			gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
			var call atomic.Int32
			second := fakeserver.New(t, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
				c.WriteLines("200 fake ready")
				for {
					line, err := c.ReadLine()
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(strings.ToLower(line), "mode"):
						c.WriteLines("200 reader")
					case strings.HasPrefix(strings.ToLower(line), "list overview.fmt"):
						c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
					case strings.HasPrefix(strings.ToLower(line), "list active"):
						n := int(call.Add(1))
						entered <- n
						if n <= len(gates) {
							<-gates[n-1]
						}
						c.WriteLines("215 list", "test.beta 1 1 y", ".")
					case strings.HasPrefix(strings.ToLower(line), "quit"):
						c.WriteLines("205 bye")
						return
					default:
						c.WriteLines("200 ok")
					}
				}
			}})
			var releases [2]sync.Once
			open := func(i int) { releases[i].Do(func() { close(gates[i]) }) }
			defer open(0)
			defer open(1)
			e.ExtraServers = fmt.Sprintf("  Server %s %d {\n    Read test.beta\n    PostTo test.beta\n  }", second.Host(), second.Port())
			p, first := e.sessionProcess()
			if err := first.Send("LIST ACTIVE\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case n := <-entered:
				if n != 1 {
					t.Fatalf("first LIST count %d", n)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("first refresh did not reach second upstream")
			}
			if err := p.Signal(signal); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("first session did not stop")
			}
			retry, reader := e.session(), e.session()
			if err := retry.Send("LIST ACTIVE\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case n := <-entered:
				if n != 2 {
					t.Fatalf("retry LIST count %d", n)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("retry did not reach second upstream")
			}
			type answer struct {
				code  int
				lines []string
			}
			answers := make(chan answer, 1)
			go func() {
				code, _ := reader.Cmd("LIST ACTIVE")
				var lines []string
				if code == 215 {
					lines = reader.ReadDotLines()
				}
				answers <- answer{code, lines}
			}()
			select {
			case got := <-answers:
				if got.code != 215 || !containsPrefix(got.lines, "test.beta ") {
					t.Errorf("reader saw interrupted partial fill: code %d, %q", got.code, got.lines)
				}
				open(1)
			case <-time.After(time.Second):
				open(1)
				select {
				case got := <-answers:
					if got.code != 215 || !containsPrefix(got.lines, "test.alpha ") || !containsPrefix(got.lines, "test.beta ") {
						t.Errorf("reader after retry: code %d, %q", got.code, got.lines)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("reader did not finish after retry was released")
				}
			}
		})
	}
}

// A forced refresh of an established list must not make other sessions
// wait for the upstream. The channel holds updatenews in LIST ACTIVE.
func TestActiveForcedRefreshReadersContinue(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.Extra = "Timeouts 3600 3600"
	bin := updatenewsBin(t, e)
	entered, release := make(chan struct{}), make(chan struct{})
	var slow atomic.Bool
	var enterOnce, releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	defer open()
	upstreamWith(t, e, fakeserver.Options{NoGreeting: true, Handler: func(c *fakeserver.Conn) {
		c.WriteLines("200 fake ready")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(strings.ToLower(line), "mode"):
				c.WriteLines("200 reader")
			case strings.HasPrefix(strings.ToLower(line), "list overview.fmt"):
				c.WriteLines("215 order", "Subject:", "From:", "Date:", "Message-ID:", "References:", ":bytes", ":lines", ".")
			case strings.HasPrefix(strings.ToLower(line), "list active"):
				if slow.Load() {
					enterOnce.Do(func() { close(entered) })
					<-release
				}
				c.WriteLines("215 list", "test.alpha 1 1 y", ".")
			case strings.HasPrefix(strings.ToLower(line), "quit"):
				c.WriteLines("205 bye")
				return
			default:
				c.WriteLines("200 ok")
			}
		}
	}})
	seed, reader := e.session(), e.session()
	if code, line := seed.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("seed: %q", line)
	}
	seed.ReadDotLines()
	slow.Store(true)
	e.writeConf()
	cmd := exec.Command(bin, "-c", e.Conf, "-a")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { open(); _ = cmd.Process.Kill() })
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("forced refresh did not reach LIST ACTIVE")
	}
	result := make(chan []string, 1)
	go func() {
		code, _ := reader.Cmd("LIST ACTIVE")
		if code == 215 {
			result <- reader.ReadDotLines()
		} else {
			result <- nil
		}
	}()
	select {
	case lines := <-result:
		if !containsPrefix(lines, "test.alpha ") {
			t.Errorf("established list: %q", lines)
		}
	case <-time.After(2 * time.Second):
		t.Error("reader waited for forced refresh instead of using the established list")
	}
	open()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("updatenews -a: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("updatenews did not finish")
	}
}

// TestActiveRefreshBlocksGroup: a session's GROUP must not wait while
// another session fetches the active list (CServer::active held the
// database's exclusive lock across the fetch). B starts once the news
// server has the refresh's LIST ACTIVE, which it then holds back 5 s.
func TestActiveRefreshBlocksGroup(t *testing.T) {
	const group = "test.alpha"
	e := newEnv(t)
	e.Extra = "Timeouts 1 3600"
	e.addArticles(group, 3)
	var slow atomic.Bool
	var lists atomic.Int32
	upstreamWith(t, e, activeHandler(&slow, &lists))

	// the list is filled once, quickly
	a := e.session()
	if code, line := a.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("A LIST ACTIVE: %q", line)
	}
	a.ReadDotLines()

	// the victim is up and has read its greeting before the refresh starts
	b := e.session()
	b.Deadline = 30 * time.Second

	time.Sleep(1500 * time.Millisecond) // Timeouts 1: the list is stale now
	slow.Store(true)

	listActive := func() int {
		n := 0
		for _, l := range e.Upstream.Lines() {
			if strings.HasPrefix(strings.ToLower(l), "list active") {
				n++
			}
		}
		return n
	}
	before := listActive()
	r := e.session()
	done := make(chan int, 1)
	sent := time.Now()
	go func() {
		code, _ := r.Cmd("LIST ACTIVE")
		done <- code
	}()
	// The refresh is in flight once the news server has its LIST ACTIVE
	// (answered after 5 s). A fixed 300 ms before could start B before
	// the refresh had begun, and B passed without testing anything.
	waitFor(t, "the refresh's LIST ACTIVE at the news server", func() bool { return listActive() > before })
	t.Logf("the refresh reached the news server %v after the request", time.Since(sent).Round(time.Millisecond))

	start := time.Now()
	code, line := b.Cmd("GROUP %s", group)
	elapsed := time.Since(start)
	if code != 211 {
		t.Fatalf("B GROUP: %q", line)
	}
	t.Logf("the waiting session was answered after %v", elapsed.Round(10*time.Millisecond))
	if code := <-done; code != 215 {
		t.Fatalf("refreshing LIST ACTIVE: %d", code)
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("a GROUP waited %v for another session's active list refresh; the database lock is held across the fetch", elapsed)
	}
}

func TestActiveRefreshOnePerWindow(t *testing.T) {
	const group = "test.alpha"
	const sessions = 4
	e := newEnv(t)
	e.Extra = "Timeouts 1 3600"
	e.addArticles(group, 3)
	var lists atomic.Int32
	var slow atomic.Bool
	upstreamWith(t, e, activeHandler(&slow, &lists))

	// fill the list once, then let it go stale
	a := e.session()
	if code, line := a.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("A LIST ACTIVE: %q", line)
	}
	a.ReadDotLines()

	// pre-start every session, so the test measures the refresh and not
	// the time a session needs to start
	cs := make([]*client.Conn, sessions)
	for i := range cs {
		cs[i] = e.session()
		cs[i].Deadline = 30 * time.Second
	}
	time.Sleep(1500 * time.Millisecond) // stale now
	slow.Store(true)
	var wg sync.WaitGroup
	wg.Add(sessions)
	for i := range cs {
		go func(c *client.Conn) {
			defer wg.Done()
			if code, _ := c.Cmd("LIST ACTIVE"); code == 215 {
				c.ReadDotLines()
			}
		}(cs[i])
	}
	wg.Wait()
	t.Logf("%d sessions, %d list active reached the news server", sessions, lists.Load())
	// the fill and one refresh for the four sessions
	if n := lists.Load(); n > 2 {
		t.Errorf("%d list active commands for %d sessions that asked at once, want at most 2 (the fill and one refresh)", n, sessions)
	}
}

// TestActiveRefreshStoppedNoRetryMark: a session stopped with SIGTERM in
// the middle of its fetch of the active list doesn't mark the list as
// "news server failed, retry later". That mark (ACTIVE_RETRY_SECONDS) made
// every other session take the list as fresh: the next LIST ACTIVE got an
// old or, as here, an empty list for up to a minute.
func TestActiveRefreshStoppedNoRetryMark(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the session process in /proc")
	}
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	var lists atomic.Int32
	var slow atomic.Bool
	slow.Store(true)
	upstreamWith(t, e, activeHandler(&slow, &lists))
	p := e.standalone()

	// the first session's fetch is slow; it is stopped in the middle
	a := e.dial()
	a.Deadline = 20 * time.Second
	a.Send("LIST ACTIVE\r\n")
	time.Sleep(1500 * time.Millisecond)
	s := childPids(t, p.Pid())
	if len(s) != 1 {
		t.Fatalf("%d session processes, want 1", len(s))
	}
	syscall.Kill(s[0], syscall.SIGTERM)
	waitFor(t, "the stopped session to end", func() bool { return len(childPids(t, p.Pid())) == 0 })
	slow.Store(false)

	// the next session's LIST ACTIVE fetches the list
	b := e.dial()
	b.Deadline = 20 * time.Second
	if code, line := b.Cmd("LIST ACTIVE"); code != 215 {
		t.Fatalf("LIST ACTIVE after the stopped fetch: %q", line)
	}
	got := b.ReadDotLines()
	if len(got) != 1 || !strings.HasPrefix(got[0], "test.alpha ") {
		t.Errorf("LIST ACTIVE after the stopped fetch: %q, want test.alpha (the stopped session must not mark the list as retried)", got)
	}
}

// TestUpstreamDrippedArticle: a news server that sends an article one byte
// every 50 ms never trips the per-read ReadTimeout (20 s here). The whole
// reply has a deadline of its own (2 s in the short-limit build): the
// client gets 403 soon and the connection is closed, not held until the
// article is complete.
func TestUpstreamDrippedArticle(t *testing.T) {
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SHORT_REPLY_LIMITS build")
	}
	e := newEnv(t)
	e.addArticles("test.alpha", 2)
	e.ServerLines = "    ReadTimeout 20\n    Retries 0"
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Drip: map[string]time.Duration{"ARTICLE": 50 * time.Millisecond},
	}})
	c := e.session()
	c.Deadline = 30 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	start := time.Now()
	code, line, err := c.TryCmd("ARTICLE 1")
	took := time.Since(start)
	if err != nil {
		t.Fatalf("ARTICLE 1: %v", err)
	}
	t.Logf("ARTICLE 1 -> %q after %v", line, took.Round(10*time.Millisecond))
	if code != 403 {
		t.Errorf("ARTICLE 1: %q, want 403 (the article never arrived in time)", line)
	}
	if took > 10*time.Second {
		t.Errorf("ARTICLE 1 took %v, want about the 2 s reply deadline", took)
	}
	if code, line := c.Cmd("DATE"); code != 111 {
		t.Errorf("DATE after it: %q", line)
	}
}

// TestUpstreamDrippedOverviewFmt: the same for LIST OVERVIEW.FMT, read when
// the connection to the news server is made. The list has no deadline of
// its own before: a server that dripped it held the first command of the
// session. Now the connection is closed after the reply deadline (2 s in
// the short-limit build) and the command fails.
func TestUpstreamDrippedOverviewFmt(t *testing.T) {
	if os.Getenv("NEWSCACHE_SHORT_REPLY_LIMITS") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SHORT_REPLY_LIMITS build")
	}
	e := newEnv(t)
	e.addArticles("test.alpha", 2)
	e.ServerLines = "    ReadTimeout 20\n    Retries 0"
	list := []string{"215 order of fields follows"}
	for i := 0; i < 30; i++ {
		list = append(list, "Subject:")
	}
	list = append(list, ".")
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Override: map[string][]string{"LIST": list},
		Drip:     map[string]time.Duration{"LIST": 50 * time.Millisecond},
	}})
	c := e.session()
	c.Deadline = 40 * time.Second
	start := time.Now()
	code, line, err := c.TryCmd("GROUP test.alpha")
	took := time.Since(start)
	if err != nil {
		t.Fatalf("GROUP: %v", err)
	}
	t.Logf("GROUP -> %q after %v", line, took.Round(10*time.Millisecond))
	if code == 211 {
		t.Errorf("GROUP: %q, want an error: the list never arrived in time", line)
	}
	if took > 10*time.Second {
		t.Errorf("GROUP took %v, want about the 2 s reply deadline", took)
	}
}

// TestUpstreamTLSReadTimeoutOnce: a TLS upstream that goes quiet is given up
// after one ReadTimeout, as a plain one is. The receive timeout of the
// socket ended GnuTLS' read, and the wait for the socket then started the
// timeout over: silence took twice ReadTimeout.
func TestUpstreamTLSReadTimeoutOnce(t *testing.T) {
	e := newEnv(t)
	requireTLS(t, e.Bin)
	e.addArticles("test.alpha", 1)
	e.ServerLines = "    ReadTimeout 3\n    Retries 0"
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		Delay: map[string]time.Duration{"ARTICLE": time.Minute},
	}})
	ca := newTestCA(t, e.Dir)
	p := newTLSProxy(t, e.Upstream.Addr(), ca.serverCert(t, []string{"localhost"}, validFrom, validUntil), false, false)
	e.ServerHost = "localhost"
	e.ServerPort = p.port()
	e.ServerOptions = "ssl"
	e.ServerLines += "\n    TLSCAFile " + ca.file
	c := e.session()
	c.Deadline = 30 * time.Second
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	start := time.Now()
	code, line, err := c.TryCmd("ARTICLE 1")
	took := time.Since(start)
	if err != nil {
		t.Fatalf("ARTICLE 1: %v", err)
	}
	t.Logf("ARTICLE 1 -> %q after %v", line, took.Round(10*time.Millisecond))
	if code != 403 {
		t.Errorf("ARTICLE 1: %q, want 403", line)
	}
	if took > 5*time.Second {
		t.Errorf("ARTICLE 1 failed after %v, want about ReadTimeout (3 s)", took)
	}
}

// TestNotCachedRegroupAfterTimeout: a client reads a not-cached group, an
// article in its middle is cancelled upstream, and after GroupTimeout the
// client selects the group again on the same connection. The group's
// numbers stay 1-3, and the overview records fetched before were kept:
// OVER still listed the cancelled article and STAT answered 223 for it,
// while ARTICLE got 423 from the news server. The records are now fetched
// anew, as GroupTimeout says.
func TestNotCachedRegroupAfterTimeout(t *testing.T) {
	const group = "test.alpha"
	e := newEnv(t)
	e.ServerOptions = "not-cached"
	e.GroupTimeout = 3
	e.addArticles(group, 3)
	c := e.session()
	if code, line := c.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	wantNumbers(t, "first XOVER 1-3", xover(t, c, 1, 3), 1, 2, 3)
	if !e.Store.RemoveArticle(group, 2) {
		t.Fatal("remove article 2 upstream")
	}
	// within GroupTimeout the records fetched before still count
	if code, line := c.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("GROUP within GroupTimeout: %q", line)
	}
	overs := e.Upstream.Count("OVER") + e.Upstream.Count("XOVER")
	wantNumbers(t, "XOVER 1-3 within GroupTimeout", xover(t, c, 1, 3), 1, 2, 3)
	if n := e.Upstream.Count("OVER") + e.Upstream.Count("XOVER") - overs; n != 0 {
		t.Errorf("XOVER within GroupTimeout asked the news server %d times, want none", n)
	}
	// GroupTimeout has passed (it counts whole seconds)
	time.Sleep(4200 * time.Millisecond)
	if code, line := c.Cmd("GROUP %s", group); code != 211 || !strings.HasPrefix(line, "211 3 1 3 ") && !strings.HasPrefix(line, "211 2 1 3 ") {
		t.Fatalf("GROUP after GroupTimeout: %q, want 211 with 1-3", line)
	}
	wantNumbers(t, "XOVER 1-3 after GroupTimeout", xover(t, c, 1, 3), 1, 3)
	if code, line := c.Cmd("STAT 2"); code != 423 {
		t.Errorf("STAT 2 (cancelled upstream) after GroupTimeout: %q, want 423", line)
	}
	if code, line := c.Cmd("STAT 3"); code != 223 {
		t.Errorf("STAT 3 after GroupTimeout: %q, want 223", line)
	}
}

// TestUpstreamArticleNumber430: a news server that answers ARTICLE <number>
// with 430 instead of 423 doesn't have the article; clients got 403.
func TestUpstreamArticleNumber430(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 3)
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		OverrideLine:  map[string][]string{"ARTICLE 2": {"430 No such article"}},
		OverrideTimes: map[string]int{"ARTICLE": 1},
	}})
	c := e.session()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	if code, line := c.Cmd("ARTICLE 2"); code != 423 {
		t.Errorf("ARTICLE 2: %q, want 423", line)
	}
	// (430 only once: the server has it now)
	if code, line := c.Cmd("ARTICLE 2"); code != 220 {
		t.Errorf("ARTICLE 2 again: %q, want 220", line)
	}
}
