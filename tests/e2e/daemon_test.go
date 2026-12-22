package e2e

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/go-while/nntp-testkit/fakeserver"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	testkit "github.com/go-while/nntp-testkit"
	"github.com/go-while/nntp-testkit/client"
	"github.com/go-while/nntp-testkit/proc"
)

// TestListenerBindError reports why a foreground daemon cannot bind.
func TestListenerBindError(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	e := newEnv(t)
	e.Listen = listener.Addr().String()
	e.writeConf()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Bin, "-n", "-c", e.Conf)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("daemon did not fail for occupied listener: %v", ctx.Err())
	}
	if err == nil {
		t.Fatal("daemon unexpectedly started on an occupied port")
	}
	prefix := strings.ToLower("can't listen on ListenTo " + e.Listen + ": ")
	text := strings.ToLower(string(out))
	// libc implementations use different EADDRINUSE descriptions.
	if !strings.Contains(text, prefix+"address already in use") &&
		!strings.Contains(text, prefix+"address in use") {
		t.Errorf("startup output %q does not report address-in-use after %q", out, prefix)
	}
}

// TestDetachedStartError: the parent of a detached daemon exited with 0
// at once, and the daemon failed later with its stderr on /dev/null: the
// start command reported success and said nothing, with no daemon running.
// Now the parent waits until the daemon listens, and exits with 1 and the
// daemon's message when it ends before that.
func TestDetachedStartError(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	e := newEnv(t)
	e.Listen = listener.Addr().String()
	e.writeConf()
	t.Cleanup(func() {
		if runtime.GOOS == "linux" {
			stopDetached(t, e.Bin, e.Conf)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Bin, "-c", e.Conf)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("start command did not return: %v", ctx.Err())
	}
	if err == nil {
		t.Fatalf("start reported success on an occupied port; output %q", out)
	}
	if !strings.Contains(strings.ToLower(string(out)), "can't listen on listento") {
		t.Errorf("start output %q does not say why the daemon ended", out)
	}
}

// TestStandaloneSession: the daemon accepts a TCP client and serves it.
func TestStandaloneSession(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.standalone()
	c := e.dial()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP: %q", line)
	}
	c.Cmd("QUIT")
}

// TestReaderQuitWhileConnecting: a reader gets exactly 205 when another
// client connects at the same time; no late reply follows QUIT.
func TestReaderQuitWhileConnecting(t *testing.T) {
	e := newEnv(t)
	e.standalone()
	prev := e.dial()

	type dialResult struct {
		c   *client.Conn
		err error
	}
	for range 20 {
		next := make(chan dialResult, 1)
		go func() {
			c, err := client.TryDial(e.Listen, 10*time.Second)
			next <- dialResult{c: c, err: err}
		}()

		if code, line := prev.Cmd("QUIT"); code != 205 {
			t.Fatalf("QUIT: %q, want 205", line)
		}
		if err := prev.ExpectNoPending(300 * time.Millisecond); err != nil {
			t.Errorf("bytes after QUIT's 205: %v", err)
		}
		prev.Close()

		result := <-next
		if result.err != nil {
			t.Fatalf("connecting next reader: %v", result.err)
		}
		prev = result.c.WithTB(t)
	}
	if code, line := prev.Cmd("QUIT"); code != 205 {
		t.Fatalf("final QUIT: %q, want 205", line)
	}
	if err := prev.ExpectNoPending(300 * time.Millisecond); err != nil {
		t.Errorf("bytes after final QUIT's 205: %v", err)
	}
}

// TestMaxConnections: one client over the limit gets exactly
// "400 too many users\r\n" and nothing else (NC-2: a NUL byte followed).
// The harness readiness connection may still occupy a slot after StartTCP
// returns. Keep the first accepted client while retrying only a temporary
// 400 for the second; never retry the actual over-limit third connection.
// maxConnectionsClients opens the two allowed clients. While the
// harness's readiness session still ends it counts, and the second client
// may get the limit's refusal: busy is that refusal, the only greeting
// retried.
func maxConnectionsClients(addr, busy string, timeout time.Duration) ([]*client.Conn, error) {
	deadline := time.Now().Add(timeout)
	var clients []*client.Conn
	fail := func(err error) ([]*client.Conn, error) {
		for _, c := range clients {
			c.Close()
		}
		return nil, err
	}
	for len(clients) < 2 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fail(fmt.Errorf("readiness timed out with %d of 2 clients accepted", len(clients)))
		}
		if remaining > time.Second {
			remaining = time.Second
		}
		c, err := client.TryDial(addr, remaining)
		if err != nil {
			return fail(fmt.Errorf("client %d greeting: %w", len(clients)+1, err))
		}
		if strings.HasPrefix(c.Greeting, "200 ") {
			clients = append(clients, c)
			continue
		}
		greeting := c.Greeting
		c.Close()
		// a session that is still ending (the harness's readiness probe,
		// whose process is only waited for on Linux) still counts
		if greeting != busy {
			return fail(fmt.Errorf("client %d unexpected greeting %q", len(clients)+1, greeting))
		}
		time.Sleep(20 * time.Millisecond)
	}
	return clients, nil
}

func TestMaxConnections(t *testing.T) {
	e := newEnv(t)
	e.MaxConnections = 2
	p := e.standalone()
	if runtime.GOOS == "linux" {
		waitForNoLinuxChildren(t, p.Pid(), 3*time.Second)
	}
	clients, err := maxConnectionsClients(e.Listen, "400 too many users", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		defer c.Close()
	}

	c3 := e.dialRaw()
	defer c3.Close()
	if c3.Greeting != "400 too many users" {
		t.Errorf("third client greeting %q, want 400 too many users", c3.Greeting)
	}
	if err := c3.ExpectNoPending(200 * time.Millisecond); err != nil {
		t.Errorf("bytes after the 400 reply: %v", err)
	}
}

// greetUntil dials addr until the greeting starts with want, for up to
// timeout.
func greetUntil(t *testing.T, addr, want string, timeout time.Duration) *client.Conn {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		c, err := client.TryDial(addr, time.Second)
		if err == nil && strings.HasPrefix(c.Greeting, want) {
			return c
		}
		if err == nil {
			c.Close()
		}
		if time.Now().After(deadline) {
			t.Fatalf("no greeting %q from %s within %s (last: %v)", want, addr, timeout, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestMaxConnectionsLogged: a client turned away at MaxConnections was
// not logged at all. The first refusal is logged with the address, the
// others are counted (a flood doesn't fill the log) and the count is
// logged when a session can be started again.
func TestMaxConnectionsLogged(t *testing.T) {
	e := newEnv(t)
	e.MaxConnections = 1
	p := e.standalone()
	if mode, err := logMode(e.Bin); err != nil || mode != "file" {
		t.Skip("binary built with syslog (configure --without-syslog to test logging)")
	}
	if runtime.GOOS == "linux" {
		waitForNoLinuxChildren(t, p.Pid(), 3*time.Second)
	}
	held := greetUntil(t, e.Listen, "200 ", 3*time.Second)
	for i := 0; i < 3; i++ {
		c := e.dialRaw()
		if c.Greeting != "400 too many users" {
			t.Fatalf("client %d greeting %q, want 400 too many users", i+2, c.Greeting)
		}
		c.Close()
	}
	log := e.waitLog("MaxConnections (1) reached, connection from 127.0.0.1 refused")
	if n := strings.Count(log, "MaxConnections (1) reached"); n != 1 {
		t.Errorf("%d log lines for the first refusal, want 1:\n%s", n, log)
	}
	held.Cmd("QUIT")
	held.Close()
	c := greetUntil(t, e.Listen, "200 ", 5*time.Second)
	defer c.Close()
	log = e.waitLog("below MaxConnections again, ")
	m := regexp.MustCompile(`below MaxConnections again, ([0-9]+) more connections refused`).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("no count of the other refusals in the log:\n%s", log)
	}
	if n, _ := strconv.Atoi(m[1]); n < 2 {
		t.Errorf("%d more connections refused in the log, want at least 2", n)
	}
}

// The readiness retry must be bounded, retain the first client, and never
// treat a wrong greeting as a transient over-limit response.
func TestMaxConnectionsReadiness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		responses []string
		wantErr   bool
	}{
		{"transient", []string{"200 ready", "400 too many users", "200 ready"}, false},
		{"persistent", []string{"200 ready", "400 too many users"}, true},
		{"wrong-response", []string{"200 ready", "503 unexpected"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			var count atomic.Int32
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					i := int(count.Add(1)) - 1
					if i >= len(tc.responses) {
						i = len(tc.responses) - 1
					}
					response := tc.responses[i]
					fmt.Fprintf(c, "%s\r\n", response)
					if strings.HasPrefix(response, "200 ") {
						go func() { io.Copy(io.Discard, c); c.Close() }()
					} else {
						c.Close()
					}
				}
			}()
			started := time.Now()
			clients, err := maxConnectionsClients(ln.Addr().String(), "400 too many users", 250*time.Millisecond)
			for _, c := range clients {
				c.Close()
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("clients=%d, error=%v, want error=%v", len(clients), err, tc.wantErr)
			}
			if time.Since(started) > 2*time.Second {
				t.Error("readiness retry exceeded its bounded deadline")
			}
			if tc.name == "transient" && count.Load() != 3 {
				t.Errorf("connections=%d, want 3", count.Load())
			}
			if tc.name == "wrong-response" && count.Load() != 2 {
				t.Errorf("wrong response was retried: connections=%d", count.Load())
			}
		})
	}
}

// TestSIGHUPReload: a changed access list takes effect after SIGHUP.
func TestSIGHUPReload(t *testing.T) {
	e := newEnv(t)
	p := e.standalone()
	c := e.dial()
	c.Cmd("QUIT")

	e.AccessList = accessEntry("10.0.0.0/8") // deny 127.0.0.1
	e.writeConf()
	if err := p.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	// The daemon reloads when accept() is interrupted; the first connection
	// after the signal may still see the old config.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := e.dialLenient()
		g := c.Greeting
		c.Close()
		if strings.HasPrefix(g, "502 ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still %q after SIGHUP, want 502 from the new access list", g)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestListenToIPv6Loopback: ListenTo [::1]:port listens on the IPv6
// loopback address. getaddrinfo was called with AI_ADDRCONFIG, which
// ignores loopback addresses: on a host without a global IPv6 address (a
// container, for example) the address didn't resolve and newscache exited.
func TestListenToIPv6Loopback(t *testing.T) {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	e := newEnv(t)
	e.Listen = addr
	e.AccessList = strings.Replace(DefaultAccessList, "  Default {", `  Client ::1/128 {
    allow read post
    List *
    Read *
    PostTo *
    Authentication none
  }
  Default {`, 1)
	e.addArticles("test.alpha", 1)
	e.standalone()
	c := e.dial()
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Errorf("GROUP over [::1]: %q, want 211", line)
	}
}

// TestListenBurstOfClients: 32 clients that connect at the same moment all
// get their greeting. The listening socket had a backlog of 4: on FreeBSD
// the connections beyond it were reset ("broken pipe" for the client).
func TestListenBurstOfClients(t *testing.T) {
	e := newEnv(t)
	e.MaxConnections = 64
	e.standalone()
	const clients = 32
	errs := make(chan error, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := client.TryDial(e.Listen, 10*time.Second)
			if err != nil {
				errs <- err
				return
			}
			if !strings.HasPrefix(c.Greeting, "20") {
				errs <- fmt.Errorf("greeting %q", c.Greeting)
			}
			c.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("one of %d simultaneous clients: %v", clients, err)
	}
}

// TestListenDefaultIPv6: ListenTo DEFAULT listens on IPv4 and IPv6. The
// daemon took the first wildcard address getaddrinfo returned, 0.0.0.0 on
// Linux, so IPv6 clients could not connect. IPv4 clients of the
// dual-stack socket must still be logged as 127.0.0.1, not
// ::ffff:127.0.0.1.
func TestListenDefaultIPv6(t *testing.T) {
	if l, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	} else {
		l.Close()
	}
	e := newEnv(t)
	// free on every address, not only on 127.0.0.1 (DEFAULT binds the
	// wildcard; another test's listener on that port made the bind fail
	// with "Address already in use"); standalone retries a collision
	port := freeDefaultPort(t)
	e.Listen = net.JoinHostPort("127.0.0.1", port)
	e.ListenTo = "DEFAULT:" + port
	e.AccessList = strings.Replace(DefaultAccessList, "  Default {", `  Client ::1/128 {
    allow read post
    List *
    Read *
    PostTo *
    Authentication none
  }
  Default {`, 1)
	e.addArticles("test.alpha", 1)
	e.standalone() // waits until 127.0.0.1:port accepts
	// (a retry after a bind collision picks another port)
	_, port, err := net.SplitHostPort(e.Listen)
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{e.Listen, net.JoinHostPort("::1", port)} {
		c, err := client.TryDial(addr, 0)
		if err != nil {
			t.Errorf("ListenTo DEFAULT: connect to %s: %v", addr, err)
			continue
		}
		c = c.For(t)
		if !strings.HasPrefix(c.Greeting, "200 ") {
			t.Errorf("%s: greeting %q", addr, c.Greeting)
		} else if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
			t.Errorf("%s: GROUP: %q", addr, line)
		}
		c.Cmd("QUIT")
		c.Close()
	}
	// The file log only exists in builds without syslog.
	if b, err := os.ReadFile(filepath.Join(e.LogDir, "newscache.log")); err == nil {
		if strings.Contains(string(b), "::ffff:") {
			t.Errorf("IPv4 client logged with an IPv4-mapped address:\n%s", b)
		}
		if !strings.Contains(string(b), "[127.0.0.1]") {
			t.Errorf("no [127.0.0.1] in the log:\n%s", b)
		}
	}
}

// TestIdleDaemonSIGTERM repeatedly stops the daemon without another client
// arriving to wake it. A signal in the gap before poll used to leave it
// asleep until a connection arrived. The small race is timing-dependent,
// so multiple independent starts exercise the transition into poll.
func TestIdleDaemonSIGTERM(t *testing.T) {
	if os.Getenv("NEWSCACHE_E2E_SHORT") == "1" {
		t.Skip("repeated 50-start stress coverage runs in full make check and race tests (NEWSCACHE_E2E_SHORT=1)")
	}
	for i := 0; i < 50; i++ {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			e := newEnv(t)
			p := e.standalone()
			if err := p.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- p.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("daemon exit after SIGTERM: %v", err)
				}
			case <-time.After(3 * time.Second):
				p.Signal(syscall.SIGKILL)
				<-done
				t.Error("idle daemon did not exit after SIGTERM")
			}
		})
	}
}

// TestPidFile: the daemon writes its pid to PidFile and removes the file
// when it stops on SIGTERM; the file stayed behind with the old pid. A
// session process ending must not remove it.
func TestPidFile(t *testing.T) {
	t.Run("removed", func(t *testing.T) {
		e := newEnv(t)
		p := e.standalone()
		pidFile := filepath.Join(e.Dir, "newscache.pid")
		checkPidFile(t, pidFile, p.Pid())
		c := e.dial()
		c.Cmd("QUIT")
		if err := c.Conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.R.ReadByte(); err != io.EOF {
			t.Fatalf("waiting for session to close after QUIT: %v", err)
		}
		c.Close()
		checkPidFile(t, pidFile, p.Pid())
		if err := p.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := p.Wait(); err != nil {
			t.Errorf("exit after SIGTERM: %v", err)
		}
		if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
			t.Errorf("pid file still there after SIGTERM (stat: %v)", err)
		}
	})
	// The daemon switches to Username after writing the file; where the
	// directory isn't writable for that user, the file is emptied.
	t.Run("emptied", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can remove files from any directory")
		}
		e := newEnv(t)
		run := filepath.Join(e.Dir, "run")
		if err := os.Mkdir(run, 0o755); err != nil {
			t.Fatal(err)
		}
		pidFile := filepath.Join(run, "newscache.pid")
		e.Extra = "PidFile " + pidFile
		p := e.standalone()
		checkPidFile(t, pidFile, p.Pid())
		if err := os.Chmod(run, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(run, 0o755) })
		if err := p.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		p.Wait()
		if b, err := os.ReadFile(pidFile); err != nil || len(b) != 0 {
			t.Errorf("pid file in a read-only directory after SIGTERM: %q, %v; want an empty file", b, err)
		}
	})
}

// TestPidFileNoFollow: the daemon opened its pid file as root with
// O_CREAT|O_TRUNC, following symlinks, in a directory newscache.conf(5)
// says to make writable for Username. That user could replace the file
// with a symlink or a hard link to any file (/etc/shadow), which root
// emptied and overwrote at the next start. Now only a regular file with
// one link is written; anything else is left alone. A stale pid file is
// still replaced. (As an ordinary user the target is the test's own file;
// the open is the same as root's.)
func TestPidFileNoFollow(t *testing.T) {
	const content = "important content, not a pid\n"
	for _, kind := range []string{"symlink", "hard link"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			victim := filepath.Join(e.Dir, "victim")
			if err := os.WriteFile(victim, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(e.Dir, "newscache.pid")
			link := os.Symlink
			if kind == "hard link" {
				link = os.Link
			}
			if err := link(victim, pidFile); err != nil {
				t.Skipf("%s: %v", kind, err)
			}
			p := e.standalone()
			c := e.dial()
			c.Cmd("QUIT")
			c.Close()
			if b, _ := os.ReadFile(victim); string(b) != content {
				t.Errorf("the daemon wrote through a %s at PidFile: target holds %q", kind, b)
			}
			p.Signal(syscall.SIGTERM)
			p.Wait()
			if b, _ := os.ReadFile(victim); string(b) != content {
				t.Errorf("after SIGTERM the %s's target holds %q", kind, b)
			}
		})
	}
	t.Run("stale file", func(t *testing.T) {
		e := newEnv(t)
		pidFile := filepath.Join(e.Dir, "newscache.pid")
		if err := os.WriteFile(pidFile, []byte("4194304999\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := e.standalone()
		checkPidFile(t, pidFile, p.Pid())
	})
}

func checkPidFile(t *testing.T, fn string, pid int) {
	t.Helper()
	b, err := os.ReadFile(fn)
	if err != nil {
		t.Fatalf("pid file: %v", err)
	}
	if got := strings.TrimSpace(string(b)); got != fmt.Sprint(pid) {
		t.Fatalf("pid file holds %q, want %d", got, pid)
	}
}

// detachedPids finds only processes started with this test's unique config.
// A pid file alone is insufficient: it may never have been written, and an
// old PID could have been reused by an unrelated process.
func detachedPids(bin, conf string) ([]int, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("detached process discovery requires Linux /proc")
	}
	match := func(args []string) bool {
		return len(args) >= 3 && args[0] == bin && args[1] == "-c" && args[2] == conf
	}
	var pids []int
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Geteuid()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err == nil && match(strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func stopDetached(t *testing.T, bin, conf string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pids, err := detachedPids(bin, conf)
		if err != nil {
			t.Errorf("find detached daemon for cleanup: %v", err)
			return
		}
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
				t.Errorf("stop detached daemon %d: %v", pid, err)
			}
		}
		if time.Now().After(deadline) {
			t.Errorf("detached daemon did not exit: %v", pids)
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// The non-Linux fallback uses the pid file, as it did before process
// discovery was added. It cannot clean up a daemon without a pid file.
func stopDetachedByPID(t *testing.T, pid int) {
	t.Helper()
	if pid > 0 {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			t.Errorf("stop detached daemon %d: %v", pid, err)
		}
	}
}

func TestStopDetachedByPID(t *testing.T) {
	cmd := exec.Command("sleep", "3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	stopDetachedByPID(t, cmd.Process.Pid)
	err := cmd.Wait()
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if err == nil || !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("pid cleanup: wait error %v, status %v; want SIGTERM", err, cmd.ProcessState)
	}
}

// startDetached starts newscache the classic way, without -n: it forks,
// the parent exits and the daemon goes on. Returns the daemon's pid from
// the pid file, or 0 if the daemon is gone again before that.
func startDetached(t *testing.T, e *env) int {
	t.Helper()
	// Linux can discover the daemon even if it never writes a pid file. Other
	// platforms retain the old pid-file cleanup: ps may truncate arguments.
	bin, conf := e.Bin, e.Conf
	pid := 0
	t.Cleanup(func() {
		if runtime.GOOS == "linux" {
			stopDetached(t, bin, conf)
		} else {
			stopDetachedByPID(t, pid)
		}
	})
	pidFile := filepath.Join(e.Dir, "newscache.pid")
	if err := exec.Command(e.Bin, "-c", e.Conf).Run(); err != nil {
		t.Fatalf("newscache: %v", err)
	}
	for i := 0; i < 50; i++ {
		b, _ := os.ReadFile(pidFile)
		if found, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && found > 0 {
			pid = found
			return found
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0
}

// The daemon can keep running when its configured pid file cannot be
// written. Cleanup must find this test's daemon even in that case.
func TestDetachedCleanupWithoutPidFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("no pid-file cleanup requires Linux /proc process discovery")
	}
	var bin, conf string
	// A second guard prevents a deliberately broken cleanup from leaving a
	// daemon behind when this regression test is used as a negative control.
	t.Cleanup(func() {
		if bin != "" && conf != "" {
			stopDetached(t, bin, conf)
		}
	})
	t.Run("daemon without pid file", func(t *testing.T) {
		e := newEnv(t)
		e.Extra = "PidFile " + filepath.Join(e.Dir, "missing", "newscache.pid")
		e.writeConf()
		bin, conf = e.Bin, e.Conf
		if pid := startDetached(t, e); pid != 0 {
			t.Fatalf("unexpected pid file: %d", pid)
		}
		pids, err := detachedPids(bin, conf)
		if err != nil || len(pids) == 0 {
			t.Fatalf("detached daemon not found before cleanup: %v, %v", pids, err)
		}
	})
	if bin == "" || conf == "" {
		return
	}
	if pids, err := detachedPids(bin, conf); err != nil || len(pids) != 0 {
		t.Errorf("detached daemon remains after cleanup: %v, %v", pids, err)
	}
}

// TestDaemonDetached: the detached daemon closed stdin, stdout and stderr
// instead of pointing them at /dev/null, so the next files it opened took
// fds 0-2: the listening socket became fd 0, and in a session process the
// client's socket became stderr (where glibc's abort messages go). And
// setugid reported a Username that doesn't exist only on that closed
// stderr: the daemon died at once, without a trace in the log.
func TestDaemonDetached(t *testing.T) {
	t.Run("stdio is /dev/null", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("reads /proc/<pid>/fd")
		}
		e := newEnv(t)
		e.addArticles("test.alpha", 1)
		e.writeConf()
		pid := startDetached(t, e)
		if pid == 0 {
			t.Fatal("the daemon wrote no pid file")
		}
		// the pid file comes before listen()
		for i := 0; i < 50; i++ {
			if nc, err := net.Dial("tcp", e.Listen); err == nil {
				nc.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		c := e.dial()
		c.Cmd("GROUP test.alpha")
		// whether fds 0-2 of pid are /dev/null; false if pid is gone
		check := func(who string, pid int) bool {
			for fd := 0; fd <= 2; fd++ {
				l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
				if err != nil && who == "session" {
					// the session of the probe above, ending
					return false
				}
				if l != "/dev/null" {
					t.Errorf("%s (pid %d): fd %d is %q (%v), want /dev/null", who, pid, fd, l, err)
				}
			}
			return true
		}
		check("daemon", pid)
		kids, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
		n := 0
		for _, k := range strings.Fields(string(kids)) {
			if kid, err := strconv.Atoi(k); err == nil && check("session", kid) {
				n++
			}
		}
		if n == 0 {
			t.Logf("no session process found under %d (no /proc/<pid>/task/<pid>/children?)", pid)
		}
		c.Cmd("QUIT")
	})
	t.Run("unknown Username is logged", func(t *testing.T) {
		e := newEnv(t)
		e.writeConf()
		b, err := os.ReadFile(e.Conf)
		if err != nil {
			t.Fatal(err)
		}
		conf := strings.Replace(string(b), "\nUsername ", "\nUsername nosuchuser_e2e\n#", 1)
		if err := os.WriteFile(e.Conf, []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		// the start command fails and shows the reason on its stderr
		out, err := exec.Command(e.Bin, "-c", e.Conf).CombinedOutput()
		if err == nil {
			t.Errorf("start succeeded with an unknown Username: %q", out)
		}
		if !strings.Contains(string(out), "Cannot get pwent for nosuchuser_e2e") {
			t.Errorf("the start output doesn't say why the daemon stopped: %q", out)
		}
		log := e.logFile()
		if !strings.Contains(log, "Cannot get pwent for nosuchuser_e2e") {
			t.Errorf("the log doesn't say why the daemon stopped:\n%s", log)
		}
	})
}

// TestNoUsernameWarning runs the daemon as root only inside an unprivileged
// user namespace: without Username it must warn that it stays root. The test
// runner and daemon's host uid remain the ordinary user running the suite.
func TestNoUsernameWarning(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs Linux user and mount namespaces")
	}
	e := newEnv(t)
	requireFileLog(e)
	if out, err := exec.Command("unshare", "-rm", "true").CombinedOutput(); err != nil {
		t.Skipf("unprivileged user and mount namespaces unavailable (unshare -rm: %v): %s", err, strings.TrimSpace(string(out)))
	}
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
	o := e.procOpts("-n")
	o.Args = append([]string{"-rm", o.Path}, o.Args...)
	o.Path = "unshare"
	p := proc.StartTCP(t, o, e.Listen)
	c := e.dial()
	c.Cmd("QUIT")
	c.Close()
	p.Signal(syscall.SIGTERM)
	p.Wait()
	if log := e.logFile(); !strings.Contains(log, "no Username in the config: running as root") {
		t.Errorf("no warning about running as root in the log:\n%s", log)
	}
}

// freePort returns a free TCP port on 127.0.0.1.
func freePort(t *testing.T) string {
	t.Helper()
	_, port, err := net.SplitHostPort(freeAddr(t))
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// serviceName returns a service name from /etc/services whose TCP port is
// free on 127.0.0.1 (and above 1024), and that port; "" if there is none.
// Minimal containers may have no such service entry. Only the name-lookup
// case skips then; the numeric CachePort cases do not depend on this file.
func serviceName(t *testing.T) (string, string) {
	b, err := os.ReadFile("/etc/services")
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") || !strings.HasSuffix(f[1], "/tcp") {
			continue
		}
		port := strings.TrimSuffix(f[1], "/tcp")
		if n, err := strconv.Atoi(port); err != nil || n <= 1024 || n >= 65536 {
			continue
		}
		if p, err := net.LookupPort("tcp", f[0]); err != nil || strconv.Itoa(p) != port {
			continue
		}
		l, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			continue
		}
		l.Close()
		return f[0], port
	}
	return "", ""
}

// TestCachePort: CachePort (without ListenTo) never worked. The test of
// its first character was the wrong way round: a service name lost its
// first letter and was read as a number ("nntp" -> "ntp"), and "#12000"
// was passed on with the "#". It also took precedence over ListenTo,
// which the documentation says it doesn't.
func TestCachePort(t *testing.T) {
	check := func(t *testing.T, e *env) {
		t.Helper()
		e.addArticles("test.alpha", 1)
		e.standalone() // waits until e.Listen accepts
		c := e.dial()
		if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
			t.Errorf("GROUP: %q", line)
		}
		c.Cmd("QUIT")
	}

	t.Run("#number", func(t *testing.T) {
		e := newEnv(t)
		port := freePort(t)
		e.Listen = "127.0.0.1:" + port
		e.NoListenTo = true
		e.Extra = "CachePort #" + port
		check(t, e)
	})

	t.Run("number", func(t *testing.T) {
		e := newEnv(t)
		port := freePort(t)
		e.Listen = "127.0.0.1:" + port
		e.NoListenTo = true
		e.Extra = "CachePort " + port
		check(t, e)
	})

	t.Run("service name", func(t *testing.T) {
		name, port := serviceName(t)
		if name == "" {
			t.Skip("no free service port above 1024 in /etc/services")
		}
		e := newEnv(t)
		e.Listen = "127.0.0.1:" + port
		e.NoListenTo = true
		e.Extra = "CachePort " + name
		check(t, e)
	})

	t.Run("ListenTo wins", func(t *testing.T) {
		e := newEnv(t)
		e.Extra = "CachePort #" + freePort(t) // ignored
		check(t, e)
	})

	t.Run("-p", func(t *testing.T) {
		e := newEnv(t)
		e.NoListenTo = true
		e.Extra = "CachePort #12000"
		e.writeConf()
		out, err := exec.Command(e.Bin, "-c", e.Conf, "-p").CombinedOutput()
		if err != nil {
			t.Fatalf("newscache -p: %v\n%s", err, out)
		}
		// read back, a ListenTo line would make CachePort ignored
		if strings.Contains(string(out), "\nListenTo ") || !strings.Contains(string(out), "\nCachePort #12000\n") {
			t.Errorf("newscache -p with only CachePort:\n%s", out)
		}
	})
}

// TestClientStalledReader: a client that stops reading in the middle of a
// big OVER or XOVER is cut off after ClientTimeout. ClientTimeout only
// covered the wait for the next command: the session stayed blocked in
// send() for good, and as it wrote while it held the group's lock, another
// session that needed the group (storing an article it read) hung too. (The
// records are written with the lock released now, see
// TestXoverStalledClientDoesNotHoldGroupLock.)
func TestClientStalledReader(t *testing.T) {
	for _, command := range []string{"OVER", "XOVER"} {
		t.Run(command, func(t *testing.T) { testClientStalledReader(t, command) })
	}
}

// TestFetchDoesNotHoldGroupLock: getarticle used to fetch an article from the
// news server while holding the group's shared lock, so a session whose fetch
// the server stalled blocked every session that needed the exclusive lock
// (storing an overview record, for instance) for up to ReadTimeout. The fetch
// is made outside the lock now and storearticle() re-checks the range.
func TestFetchDoesNotHoldGroupLock(t *testing.T) {
	const group = "test.alpha"
	e := newEnv(t)
	e.ClientTimeout = 30
	e.ServerLines = "ReadTimeout 3"
	e.addArticles(group, 5)
	upstreamWith(t, e, fakeserver.Options{Faults: fakeserver.Faults{
		// the article fetch hangs, as a slow news server does
		Delay: map[string]time.Duration{"ARTICLE": 5 * time.Second},
	}})

	a := e.session()
	if code, line := a.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("A GROUP: %q", line)
	}
	if err := a.Send("ARTICLE 1\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // A is now waiting for its article

	b := e.session()
	b.Deadline = 20 * time.Second
	if code, line := b.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("B GROUP: %q", line)
	}
	// XOVER stores the overview records it fetches: that needs the exclusive
	// lock, which A held across its fetch before the fix.
	start := time.Now()
	code, line := b.Cmd("XOVER 1-5")
	elapsed := time.Since(start)
	if code != 224 {
		t.Fatalf("B XOVER: %q", line)
	}
	b.ReadDotLines()
	t.Logf("second session waited %v while the first session's article fetch hung (ReadTimeout 3 s)", elapsed.Round(10*time.Millisecond))
	if elapsed > 1500*time.Millisecond {
		t.Errorf("the second session waited %v for the group lock while another session was fetching an article; the fetch holds the shared lock", elapsed)
	}
}

func testClientStalledReader(t *testing.T, command string) {
	t.Helper()
	const group = "alt.binaries.stall"
	e := newEnv(t)
	e.ClientTimeout = 3
	e.Store.AddGenerated(group, "", fakeserver.Generator{Low: 1, High: 40000})
	mode, err := logMode(e.Bin)
	if err != nil {
		t.Fatal(err)
	}
	haveLog := mode != "syslog"
	// A's session end is seen in the daemon's children: /proc, or pgrep -P
	// without /proc (FreeBSD, macOS)
	if _, ok := daemonChildren(os.Getpid()); !ok {
		t.Skip("can't list a process's children (no /proc, no pgrep) to see the session end")
	}
	p := e.standalone()
	// standalone()'s readiness check is a session of its own
	waitForNoLinuxChildren(t, p.Pid(), 10*time.Second)

	// Fill the cache first, so that A's reply below comes from the spool
	// and its socket fills at once: the time to the session's end must not
	// count how fast the fake upstream, which runs in this process (slow
	// under -race), serves 40000 records.
	w := e.dial()
	w.Deadline = 60 * time.Second
	if code, line := w.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("warming GROUP: %q", line)
	}
	if code, line := w.Cmd("%s 1-40000", command); code != 224 {
		t.Fatalf("warming %s: %q", command, line)
	}
	if n := len(w.ReadDotLines()); n != 40000 {
		t.Fatalf("warming %s returned %d records, want 40000", command, n)
	}
	w.Cmd("QUIT")
	waitForNoLinuxChildren(t, p.Pid(), 10*time.Second)

	a, err := net.Dial("tcp", e.Listen)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.(*net.TCPConn).SetReadBuffer(4096)
	ra := bufio.NewReader(a)
	a.SetDeadline(time.Now().Add(60 * time.Second))
	ra.ReadString('\n') // greeting
	io.WriteString(a, "GROUP "+group+"\r\n")
	if l, err := ra.ReadString('\n'); err != nil || !strings.HasPrefix(l, "211") {
		t.Fatalf("A: GROUP: %q %v", l, err)
	}
	// The daemon's only child is A's session.
	kids := linuxProcChildren(t, p.Pid())
	if len(kids) != 1 {
		t.Fatalf("daemon children before the stall = %v, want A's session", kids)
	}
	aPid := kids[0]
	stallStart := time.Now()
	// When A's session ends, seen from the request: checked at the end,
	// after B, which a busy machine slows down.
	// (Not through linuxProcChildren: no t.Fatal from this goroutine,
	// and it stops with the test when the session doesn't end.)
	sessionEnd := make(chan time.Duration, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			kids, ok := daemonChildren(p.Pid())
			if ok && !slices.Contains(kids, aPid) {
				sessionEnd <- time.Since(stallStart)
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	io.WriteString(a, command+" 1-40000\r\n")
	// A reads the status line and a little, then nothing more
	if l, err := ra.ReadString('\n'); err != nil || !strings.HasPrefix(l, "224") {
		t.Fatalf("A: %s: %q %v", command, l, err)
	}
	time.Sleep(2 * time.Second)

	b := e.dial()
	b.Deadline = 20 * time.Second
	start := time.Now()
	if code, line := b.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("B: GROUP: %q", line)
	}
	if code, line := b.Cmd("ARTICLE 39999"); code != 220 {
		t.Fatalf("B: ARTICLE 39999: %q, want 220 (not blocked by A)", line)
	}
	b.ReadDotLines()
	t.Logf("B served after %v", time.Since(start).Round(100*time.Millisecond))

	// A's session must end one ClientTimeout after the request (the send
	// timeout): 3.0 to 3.1 s with ClientTimeout 3, 3.3 s under -race. It
	// used to stay blocked in send() for good (3cefac9), and a failed send
	// that left its data in the buffer made the next flush wait for the
	// timeout again: 6.0 s here (763126c). The bound is 1.5 ClientTimeouts.
	endBound := time.Duration(e.ClientTimeout) * 1500 * time.Millisecond
	select {
	case d := <-sessionEnd:
		t.Logf("the stalled session ended %v after the request", d.Round(time.Millisecond))
		if d > endBound {
			t.Errorf("stalled reader's session %s ended %v after the request, want within %v", aPid, d.Round(time.Millisecond), endBound)
		}
	case <-time.After(endBound - time.Since(stallStart) + 10*time.Second):
		t.Errorf("stalled reader's session %s still running %v after the request, want it gone within %v", aPid, time.Since(stallStart).Round(time.Millisecond), endBound)
	}
	// With a log file: the session ended because the send failed. (Not
	// the time of its end: that line comes at the first failed write.)
	if !haveLog {
		return
	}
	for {
		log := e.logFile()
		if strings.Contains(log, "can't be written to, session ended") {
			break
		}
		if time.Since(stallStart) > endBound+10*time.Second {
			t.Errorf("stalled reader's session not logged as ended %v after the request", time.Since(stallStart).Round(time.Millisecond))
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestClientPostStall: a client that sends POST, part of the article and
// then nothing is cut off after ClientTimeout (plus a little), and the
// article isn't posted. Reading the article had no timeout.
func TestClientPostStall(t *testing.T) {
	e := newEnv(t)
	e.ClientTimeout = 2
	e.addArticles("test.alpha", 1)
	e.standalone()
	conn, err := net.Dial("tcp", e.Listen)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(40 * time.Second))
	r := bufio.NewReader(conn)
	r.ReadString('\n') // greeting
	io.WriteString(conn, "POST\r\n")
	if l, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(l, "340") {
		t.Fatalf("POST: %q %v", l, err)
	}
	io.WriteString(conn, "Newsgroups: test.alpha\r\nSubject: stalled\r\n")
	start := time.Now()
	// the server must end the session; whatever it answers, then EOF
	for {
		if _, err := r.ReadString('\n'); err != nil {
			break
		}
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("session ended after %v, want ClientTimeout plus a little", d)
	}
	if n := len(e.Store.Posted()); n != 0 {
		t.Errorf("upstream got %d posted articles, want none", n)
	}
}

// TestStandaloneSpoolUnavailable: when a session can't open the spool, the
// client gets "400 ... service not available" before the connection is
// closed. In standalone mode the reply stayed in the socket stream's
// buffer (the session exited without flushing it), so the client saw only
// the connection close.
func TestStandaloneSpoolUnavailable(t *testing.T) {
	e := newEnv(t)
	e.standalone()
	if err := os.RemoveAll(e.Spool); err != nil {
		t.Fatal(err)
	}
	nc, err := net.DialTimeout("tcp", e.Listen, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(nc).ReadString('\n')
	if !strings.HasPrefix(line, "400 ") {
		t.Fatalf("greeting without a spool: %q, %v; want 400", line, err)
	}
}

// TestLongClientName: a client whose host name has more than 63
// characters is known by that name: Client entries for it match, and the
// log shows it. The name buffer had MAXHOSTNAMELEN (64 on Linux) bytes,
// so getnameinfo failed, and such clients were taken for their address
// (and got the Default entry). The name comes from an /etc/hosts of the
// test's own, bind-mounted in a user and mount namespace (skipped where
// the system doesn't allow one), with an nsswitch.conf that reads host
// names from files first (Arch asks systemd-resolved first, which
// answers 127.0.0.1 with "localhost" itself).
func TestLongClientName(t *testing.T) {
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user and mount namespace here (unshare -rm: %v)", err)
	}
	name := "a-client-with-a-host-name-of-more-than-sixty-four-characters.dialup.example.test"
	e := newEnv(t)
	hosts := filepath.Join(e.Dir, "hosts")
	if err := os.WriteFile(hosts, []byte("127.0.0.1 "+name+"\n::1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the system's nsswitch.conf with "hosts: files" (glibc only; musl
	// has none and reads /etc/hosts anyway)
	nss := filepath.Join(e.Dir, "nsswitch.conf")
	if b, err := os.ReadFile("/etc/nsswitch.conf"); err == nil {
		var lines []string
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == "hosts:" {
				l = "hosts: files"
			}
			lines = append(lines, l)
		}
		if err := os.WriteFile(nss, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.AccessList = accessEntry(name)
	e.Extra = "LogStyle hostname ip-address"
	e.writeConf()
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
	o := e.procOpts("-n")
	o.Env = append(o.Env, "HOSTS="+hosts, "NSS="+nss)
	o.Args = append([]string{"-rm", "/bin/sh", "-c",
		`mount --bind "$HOSTS" /etc/hosts || exit 99
if [ -e "$NSS" ]; then mount --bind "$NSS" /etc/nsswitch.conf || exit 99; fi
exec "$@"`, "nc", o.Path}, o.Args...)
	o.Path = "unshare"
	proc.StartTCP(t, o, e.Listen)

	c := e.dialRaw()
	if !strings.HasPrefix(c.Greeting, "200 ") {
		t.Fatalf("greeting for %s: %q, want 200 (its Client entry)", name, c.Greeting)
	}
	c.Cmd("QUIT")
	e.waitLog(name + " [127.0.0.1] connect")
}

// childPids returns the pids of pid's child processes (Linux: from /proc).
func childPids(t *testing.T, pid int) []int {
	t.Helper()
	dirs, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, d := range dirs {
		b, err := os.ReadFile(d)
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold blanks
		s := string(b)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(f) > 1 && f[1] == strconv.Itoa(pid) {
			n, _ := strconv.Atoi(strings.Fields(s)[0])
			out = append(out, n)
		}
	}
	return out
}

// running reports whether process pid exists and isn't a zombie.
func running(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(f) > 0 && f[0] != "Z"
}

// TestSIGTERMEndsSessions: SIGTERM to the daemon ends its sessions: an
// idle one gets "400 ... service discontinued" at once, and one blocked
// in sending to a client that doesn't read ends too. The daemon exited
// without telling its sessions, and a session noticed SIGTERM only after
// the next command line, so both kept running until ClientTimeout.
func TestSIGTERMEndsSessions(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the session processes in /proc")
	}
	const group = "alt.binaries.stall"
	e := newEnv(t)
	e.ClientTimeout = 600
	e.Store.AddGenerated(group, "", fakeserver.Generator{Low: 1, High: 40000})
	p := e.standalone()

	// a: idle after the greeting
	a := e.dial()
	// b: stops reading in the middle of a big XOVER
	b, err := net.Dial("tcp", e.Listen)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.(*net.TCPConn).SetReadBuffer(4096)
	rb := bufio.NewReader(b)
	b.SetDeadline(time.Now().Add(60 * time.Second))
	rb.ReadString('\n') // greeting
	io.WriteString(b, "GROUP "+group+"\r\nXOVER 1-40000\r\n")
	if l, err := rb.ReadString('\n'); err != nil || !strings.HasPrefix(l, "211") {
		t.Fatalf("b: GROUP: %q %v", l, err)
	}
	if l, err := rb.ReadString('\n'); err != nil || !strings.HasPrefix(l, "224") {
		t.Fatalf("b: XOVER: %q %v", l, err)
	}
	time.Sleep(2 * time.Second)
	sessions := childPids(t, p.Pid())
	if len(sessions) != 2 {
		t.Fatalf("daemon %d has the children %v, want 2 sessions", p.Pid(), sessions)
	}

	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	a.Deadline = 5 * time.Second
	code, line, err := a.ReadStatus()
	if err != nil || code != 400 {
		t.Errorf("idle session after SIGTERM: %q, %v; want 400", line, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, pid := range sessions {
		for running(pid) {
			if time.Now().After(deadline) {
				t.Errorf("session %d still runs 5 s after SIGTERM to the daemon", pid)
				syscall.Kill(pid, syscall.SIGKILL)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// main installs catchsignal for SIGINT and ignores SIGUSR1/SIGUSR2 in both
// master and session processes. SIGQUIT is deliberately untested because
// NewsCache does not handle it; its default action is not a designed contract.
func TestAdditionalSignalBehavior(t *testing.T) {
	for _, role := range []string{"daemon", "session"} {
		for _, tc := range []struct {
			name string
			sig  syscall.Signal
		}{
			{"SIGINT", syscall.SIGINT},
			{"SIGUSR1", syscall.SIGUSR1},
			{"SIGUSR2", syscall.SIGUSR2},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				e := newEnv(t)
				e.ClientTimeout = 120
				e.addArticles("test.alpha", 1)
				e.writeConf()
				mode := "-i"
				if role == "daemon" {
					mode = "-n"
				}
				o := e.procOpts(mode)
				var p *proc.Process
				var c *client.Conn
				if role == "daemon" {
					p = proc.StartTCP(t, o, e.Listen)
					c = e.dial()
				} else {
					p = proc.StartStdio(t, o)
					c = client.New(t, p.Conn())
					if _, err := c.ReadGreeting(); err != nil {
						t.Fatal(err)
					}
				}
				if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
					t.Fatalf("GROUP before signal: %q, want 211", line)
				}
				closed := func() {
					t.Helper()
					if line, err := c.ReadLine(); line != "" || !errors.Is(err, io.EOF) {
						t.Fatalf("connection after signal/QUIT: %q, %v; want EOF without trailing bytes", line, err)
					}
				}
				quit := func() {
					t.Helper()
					if code, line := c.Cmd("QUIT"); code != 205 {
						t.Fatalf("QUIT: %q, want 205", line)
					}
					closed()
				}
				if err := p.Signal(tc.sig); err != nil {
					t.Fatal(err)
				}
				switch tc.sig {
				case syscall.SIGINT:
					if code, line, err := c.ReadStatus(); err != nil || code != 400 || !strings.Contains(line, "service discontinued") {
						t.Fatalf("after SIGINT: %q, %v; want 400 service discontinued", line, err)
					}
					closed()
					if err := p.Wait(); err != nil {
						t.Fatalf("graceful SIGINT exit: %v", err)
					}
					if role == "daemon" {
						if _, err := os.Stat(filepath.Join(e.Dir, "newscache.pid")); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("pid file after graceful SIGINT: %v, want removed", err)
						}
					}
				case syscall.SIGUSR1, syscall.SIGUSR2:
					if code, line := c.Cmd("DATE"); code != 111 {
						t.Fatalf("DATE after ignored signal: %q, want 111", line)
					}
					if code, line := c.Cmd("ARTICLE 1"); code != 220 {
						t.Fatalf("ARTICLE after ignored signal: %q, want 220", line)
					}
					if article := c.ReadDotLines(); !containsLine(article, "body of article 1") {
						t.Errorf("ARTICLE after ignored signal lacks the body: %q", article)
					}
					quit()
					if role == "daemon" {
						fresh := e.dial()
						if code, line := fresh.Cmd("DATE"); code != 111 {
							t.Fatalf("new connection after ignored signal: %q, want 111", line)
						}
						if code, line := fresh.Cmd("QUIT"); code != 205 {
							t.Fatalf("new connection QUIT: %q, want 205", line)
						}
						if err := p.Signal(syscall.SIGTERM); err != nil {
							t.Fatal(err)
						}
					}
					if err := p.Wait(); err != nil {
						t.Fatalf("clean exit after ignored signal: %v", err)
					}
				}
			})
		}
	}
}

// A compiled-only hook raises SIGINT after the GROUP reply is flushed and
// after the command loop checked Xsignal, before its next input read. No
// client command or timing sleep may be needed to finish the shutdown.
func TestInetdSIGINTBeforeRead(t *testing.T) {
	if os.Getenv("NEWSCACHE_INETD_SIGINT_WINDOW_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_INETD_SIGINT_WINDOW build")
	}
	e := newEnv(t)
	e.ClientTimeout = 120
	e.addArticles("test.alpha", 1)
	e.writeConf()
	o := e.procOpts("-i")
	o.Env = append(o.Env, "NEWSCACHE_TEST_INETD_SIGINT_WINDOW=1")
	p := proc.StartStdio(t, o)
	c := client.New(t, p.Conn())
	if _, err := c.ReadGreeting(); err != nil {
		t.Fatal(err)
	}
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("GROUP before the injected signal: %q, want 211", line)
	}
	if code, line, err := c.ReadStatus(); err != nil || code != 400 || !strings.Contains(line, "service discontinued") {
		t.Fatalf("SIGINT before input read: %q, %v; want unsolicited 400 without another command", line, err)
	}
	if line, err := c.ReadLine(); line != "" || !errors.Is(err, io.EOF) {
		t.Fatalf("after injected SIGINT: %q, %v; want EOF", line, err)
	}
	if err := p.Wait(); err != nil {
		t.Fatalf("exit after injected SIGINT: %v", err)
	}
	if !strings.Contains(p.Stderr(), "test hook: SIGINT before inetd read") {
		t.Fatal("test hook did not run; this was not the deterministic read-window case")
	}
}

// Real inetd commonly supplies dup()s of one socket as stdin and stdout.
// The signal-aware input must not leave stdout nonblocking or lose its reply.
func TestInetdSharedSocket(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.writeConf()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	peer, err := net.DialTimeout("tcp", listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	file, err := server.(*net.TCPConn).File()
	server.Close()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(e.Bin, "-c", e.Conf, "-i")
	cmd.Stdin, cmd.Stdout = file, file
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		peer.Close()
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			t.Logf("inetd shared-socket stderr: %s", stderr.String())
		}
	})
	c := client.New(t, peer)
	if _, err := c.ReadGreeting(); err != nil {
		t.Fatal(err)
	}
	if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
		t.Fatalf("shared-socket GROUP: %q, want 211", line)
	}
	if code, line := c.Cmd("ARTICLE 1"); code != 220 {
		t.Fatalf("shared-socket ARTICLE: %q, want 220", line)
	}
	if article := c.ReadDotLines(); !containsLine(article, "body of article 1") {
		t.Fatalf("shared-socket ARTICLE body missing: %q", article)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if code, line, err := c.ReadStatus(); err != nil || code != 400 || !strings.Contains(line, "service discontinued") {
		t.Fatalf("shared-socket SIGINT: %q, %v; want 400 service discontinued", line, err)
	}
	if line, err := c.ReadLine(); line != "" || !errors.Is(err, io.EOF) {
		t.Fatalf("shared socket after SIGINT: %q, %v; want EOF", line, err)
	}
	select {
	case <-done:
		if waitErr != nil {
			t.Fatalf("shared-socket inetd exit: %v", waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shared-socket inetd did not exit after SIGINT")
	}
}

// TestSigchldStress: the SIGCHLD handler logged "<pid> returned <n>" for
// a session that ended with an error, from inside the signal handler. The
// Logger isn't async-signal-safe (malloc, localtime_r, stdio, syslog):
// when the signal came while the daemon itself was logging, the handler
// blocked on a lock its own process held, and the daemon hung for good
// (it accepted nothing, systemd saw a live process). Here every session
// fails (SpoolDirectory is a file) while SIGHUP makes the daemon log a
// reload line every 200 microseconds; afterwards the daemon must still
// answer, and the "returned 1" lines must still be logged (from the main
// loop now), and one SIGHUP after the burst must reread the good config
// at once. The window is small: the old code hung after 30-60 seconds of
// this, so the default run (5 s) mainly checks the logging and the
// reread; NEWSCACHE_STRESS=120s runs longer.
func TestSigchldStress(t *testing.T) {
	if os.Getenv("NEWSCACHE_E2E_SHORT") == "1" {
		t.Skip("repeated signal stress coverage runs in full make check and race tests (NEWSCACHE_E2E_SHORT=1)")
	}
	dur := 5 * time.Second
	if d, err := time.ParseDuration(os.Getenv("NEWSCACHE_STRESS")); err == nil {
		dur = d
	}
	e := newEnv(t)
	e.MaxConnections = 64
	p := e.standalone()
	good, err := os.ReadFile(e.Conf)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(good), "SpoolDirectory "+e.Spool, "SpoolDirectory "+e.Conf, 1)
	if err := os.WriteFile(e.Conf, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	p.Signal(syscall.SIGHUP)
	time.Sleep(200 * time.Millisecond)

	stop := time.Now().Add(dur)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(stop) {
				c, err := net.DialTimeout("tcp", e.Listen, 2*time.Second)
				if err != nil {
					continue
				}
				c.SetDeadline(time.Now().Add(3 * time.Second))
				bufio.NewReader(c).ReadString('\n')
				c.Close()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for time.Now().Before(stop) {
			p.Signal(syscall.SIGHUP)
			time.Sleep(200 * time.Microsecond)
		}
	}()
	wg.Wait()

	// Let the burst settle before the one SIGHUP that counts: no session
	// left (Linux) and the log unchanged for a while, so that no reread
	// of the burst is still pending or running.
	mode, err := logMode(e.Bin)
	if err != nil {
		t.Fatal(err)
	}
	haveLog := mode != "syslog"
	logPath := filepath.Join(e.LogDir, "newscache.log")
	logSize := func() int64 {
		fi, err := os.Stat(logPath)
		if err != nil {
			return -1
		}
		return fi.Size()
	}
	self := strconv.Itoa(os.Getpid())
	_, procErr := os.ReadFile(filepath.Join("/proc", self, "task", self, "children"))
	haveProc := runtime.GOOS == "linux" && procErr == nil
	settle := time.Now().Add(20 * time.Second)
	for last, stable := logSize(), time.Now(); ; {
		time.Sleep(50 * time.Millisecond)
		if haveProc && len(linuxProcChildren(t, p.Pid())) > 0 {
			stable = time.Now()
		}
		if n := logSize(); n != last {
			last, stable = n, time.Now()
		}
		if time.Since(stable) >= 500*time.Millisecond {
			break
		}
		if time.Now().After(settle) {
			wchan, _ := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", p.Pid()))
			t.Fatalf("the burst did not settle within 20 s (hung? wchan %q)", wchan)
		}
	}

	// The good config again, written to a new file and renamed so that a
	// reread can't see it half written, then one SIGHUP. The daemon must
	// reread at once (the handler wakes its poll()); a lost or late
	// SIGHUP is the defect to catch, so it is not sent again. With a log
	// file the test waits for the "reread" line and then dials once: the
	// first session must get the new configuration. Without one it can
	// only poll for the greeting.
	tmp := e.Conf + ".new"
	if err := os.WriteFile(tmp, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.Conf); err != nil {
		t.Fatal(err)
	}
	const rereadBound = time.Second
	off := logSize()
	hup := time.Now()
	p.Signal(syscall.SIGHUP)
	if haveLog {
		marker := "reread " + e.Conf + "\n"
		for {
			b, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if off >= 0 && int64(len(b)) >= off && strings.Contains(string(b[off:]), marker) {
				t.Logf("reread logged %v after the SIGHUP", time.Since(hup).Round(time.Millisecond))
				break
			}
			if time.Since(hup) > rereadBound {
				wchan, _ := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", p.Pid()))
				t.Fatalf("no %q in the log %v after the one SIGHUP, want within %v (lost or late reread? hung? wchan %q)",
					strings.TrimSpace(marker), time.Since(hup).Round(time.Millisecond), rereadBound, wchan)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	var greeting string
	var gerr error
	for {
		c, err := net.DialTimeout("tcp", e.Listen, 2*time.Second)
		if err == nil {
			// After the logged reread the daemon must just answer; in
			// a syslog build every read ends with the bound itself, so
			// a 200 that comes later fails instead of passing.
			deadline := time.Now().Add(10 * time.Second)
			if !haveLog {
				deadline = hup.Add(rereadBound)
			}
			c.SetDeadline(deadline)
			greeting, gerr = bufio.NewReader(c).ReadString('\n')
			c.Close()
		} else {
			greeting, gerr = "", err
		}
		if strings.HasPrefix(greeting, "200") || haveLog || time.Since(hup) > rereadBound {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.HasPrefix(greeting, "200") {
		wchan, _ := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", p.Pid()))
		t.Fatalf("daemon after the stress and one SIGHUP: greeting %q, %v (hung? wchan %q)", greeting, gerr, wchan)
	}
	if b, err := os.ReadFile(logPath); err == nil &&
		!strings.Contains(string(b), " returned 1") {
		t.Errorf("no \"<pid> returned 1\" line in the log for the failed sessions")
	}
}

// waitFor polls cond until it holds; it fails the test after 20 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached within 20 s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSIGTERMNoReconnect: a session that waits for the news server when
// SIGTERM comes (no greeting yet, a reply held back) ends without a new
// connection to it. It reconnected: the retries of connect() (Retries
// times, a second apart) and of issue(), and with ConnectTimeout the
// connect cleared the signal's mark, so the new connection was set up
// and the command sent again. The test signals once the news server has
// the connection or the command and counts its connections afterwards;
// nothing depends on timing.
func TestSIGTERMNoReconnect(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    fakeserver.Options
		lines   string // ServerLines
		command string // the client's command that reaches the news server
		ready   func(*fakeserver.Server) bool
	}{
		{"no greeting", fakeserver.Options{NoGreeting: true}, "    ConnectTimeout 0",
			"GROUP test.alpha",
			func(s *fakeserver.Server) bool { return s.Accepted() >= 1 }},
		{"no greeting, ConnectTimeout", fakeserver.Options{NoGreeting: true}, "    ConnectTimeout 30",
			"GROUP test.alpha",
			func(s *fakeserver.Server) bool { return s.Accepted() >= 1 }},
		{"reply held back", fakeserver.Options{Faults: fakeserver.Faults{
			Delay: map[string]time.Duration{"ARTICLE": time.Minute}}}, "    ConnectTimeout 0",
			"ARTICLE 1",
			func(s *fakeserver.Server) bool { return s.Count("ARTICLE") >= 1 }},
		{"reply held back, ConnectTimeout", fakeserver.Options{Faults: fakeserver.Faults{
			Delay: map[string]time.Duration{"ARTICLE": time.Minute}}}, "    ConnectTimeout 30",
			"ARTICLE 1",
			func(s *fakeserver.Server) bool { return s.Count("ARTICLE") >= 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			e.ServerLines = tc.lines
			tc.opts.Deadline = 2 * time.Minute
			upstreamWith(t, e, tc.opts)
			p, c := e.sessionProcess()
			if tc.command == "ARTICLE 1" {
				if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
					t.Fatalf("GROUP: %q", line)
				}
			}
			if err := c.Send(tc.command + "\r\n"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the news server has the "+tc.command, func() bool { return tc.ready(e.Upstream) })
			accepted := e.Upstream.Accepted()
			if err := p.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.Done():
			case <-time.After(30 * time.Second):
				t.Fatal("the session still runs 30 s after SIGTERM")
			}
			if n := e.Upstream.Accepted() - accepted; n != 0 {
				t.Errorf("%d new connections to the news server after SIGTERM, want none", n)
			}
			// (without a greeting the command never got there)
			if n := e.Upstream.Count("ARTICLE"); tc.command == "ARTICLE 1" && n != 1 {
				t.Errorf("the news server got %q %d times, want once", tc.command, n)
			}
		})
	}
}

// fullListener: an address on 127.0.0.1 where a connect waits (its SYN
// goes unanswered) instead of being refused (testkit.BlackholeAddr: a
// listen queue filled up). The test is skipped where such a connect
// doesn't wait.
func fullListener(t *testing.T) (host, port string) {
	t.Helper()
	host, port, err := net.SplitHostPort(testkit.BlackholeAddr(t, "127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

// connecting reports whether a connection to 127.0.0.1:port waits for
// the answer to its SYN (Linux: /proc/net/tcp); elsewhere it waits half a
// second and says yes.
func connecting(t *testing.T, port string) bool {
	t.Helper()
	if runtime.GOOS != "linux" {
		time.Sleep(500 * time.Millisecond)
		return true
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("0100007F:%04X", n)
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		// sl local_address rem_address st: 02 is SYN_SENT
		if len(f) > 3 && f[2] == want && f[3] == "02" {
			return true
		}
	}
	return false
}

// TestConnectTimeoutDefault: ConnectTimeout was 0 by default, which
// leaves the connect to the system: a news server that doesn't answer
// (its SYNs are dropped, here by a full listen queue) held each command
// about two minutes per address, with no reply to the client. The
// default is 30 seconds now: newscache -p shows it, and the client gets
// its reply after that.
func TestConnectTimeoutDefault(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	e.ServerHost, e.ServerPort = fullListener(t)
	e.writeConf()
	out, err := exec.Command(e.Bin, "-c", e.Conf, "-p").CombinedOutput()
	if err != nil {
		t.Fatalf("newscache -p: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ConnectTimeout 30\n") {
		t.Errorf("newscache -p doesn't show ConnectTimeout 30 for a server without the line:\n%s", out)
	}
	p, c := e.sessionProcess()
	defer p.Stop()
	start := time.Now()
	if err := c.Send("GROUP test.alpha\r\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the connect to the news server", func() bool { return connecting(t, e.ServerPort) })
	// (not ReadStatus: the client's own deadline is shorter)
	if err := c.Conn.SetReadDeadline(start.Add(65 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := c.R.ReadString('\n')
	if err != nil {
		t.Fatalf("no reply 65 s after GROUP while the news server doesn't answer the connect: %v", err)
	}
	t.Logf("reply %q after %s", strings.TrimSpace(line), time.Since(start).Round(time.Second))
}

// TestSIGTERMBlockedConnect: SIGTERM while the connect to the news server
// waits for its answer. With ConnectTimeout 0 (the system's limit) the
// interrupted connect was started again and waited for the system's
// timeout (minutes).
func TestSIGTERMBlockedConnect(t *testing.T) {
	for _, lines := range []string{"    ConnectTimeout 0", "    ConnectTimeout 30"} {
		t.Run(fmt.Sprintf("%q", strings.TrimSpace(lines)), func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			e.ServerHost, e.ServerPort = fullListener(t)
			e.ServerLines = lines
			p, c := e.sessionProcess()
			if err := c.Send("GROUP test.alpha\r\n"); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the connect to the news server", func() bool { return connecting(t, e.ServerPort) })
			if err := p.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the session still runs 10 s after SIGTERM")
			}
		})
	}
}

// TestSIGTERMSignalWindow: a compiled-only hook raises SIGTERM after the
// last check of the stop indicator, right before the connect to the news
// server or the read of its greeting: the signal interrupts no system
// call there. The wait must still end within a few seconds (an alarm
// every second after the signal), not when the news server answers or
// times out. With a news server that answers at once, the connect that
// began in that moment is closed unused: no command reaches the server.
func TestSIGTERMSignalWindow(t *testing.T) {
	if os.Getenv("NEWSCACHE_SIGNAL_WINDOW_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SIGNAL_WINDOW build")
	}
	for _, tc := range []struct {
		call, lines string
		answers     bool // the news server answers at once
	}{
		{"connect", "    ConnectTimeout 0", false},
		{"connect", "    ConnectTimeout 30", false},
		{"connect", "", true},
		{"recv", "", false},
		{"recv", "    ConnectTimeout 30", false},
	} {
		t.Run(fmt.Sprintf("%s %q answers=%v", tc.call, strings.TrimSpace(tc.lines), tc.answers), func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			e.ServerLines = tc.lines
			switch {
			case tc.answers:
				upstreamWith(t, e, fakeserver.Options{Deadline: 2 * time.Minute})
			case tc.call == "connect":
				e.ServerHost, e.ServerPort = fullListener(t)
			default:
				upstreamWith(t, e, fakeserver.Options{NoGreeting: true, Deadline: 2 * time.Minute})
			}
			e.writeConf()
			o := e.procOpts("-i")
			o.Env = append(o.Env, "NEWSCACHE_TEST_SIGTERM_BEFORE="+tc.call)
			p := proc.StartStdio(t, o)
			c := client.New(t, p.Conn())
			if _, err := c.ReadGreeting(); err != nil {
				t.Fatal(err)
			}
			if err := c.Send("GROUP test.alpha\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the session still runs 10 s after the signal")
			}
			if !strings.Contains(p.Stderr(), "test hook: SIGTERM before "+tc.call) {
				t.Fatal("test hook did not run; this was not the signal-window case")
			}
			if e.Upstream != nil {
				if n := e.Upstream.Accepted(); n > 1 {
					t.Errorf("%d connections to the news server, want at most 1", n)
				}
				if l := e.Upstream.Lines(); len(l) != 0 {
					t.Errorf("the news server got %q after the signal, want nothing", l)
				}
			}
		})
	}
}

// postSession is one client session for the POST stop tests: an inetd
// process (newscache -i), or a foreground daemon (newscache -n) and its
// child for this client. A signal goes to the session process only; the
// daemon keeps running.
type postSession struct {
	c   *client.Conn
	p   *proc.Process // the inetd process, or the daemon
	pid int           // the daemon's session process; 0 in inetd mode
}

func startPostSession(t *testing.T, e *env, daemon bool, extra ...string) *postSession {
	t.Helper()
	e.writeConf()
	if !daemon {
		o := e.procOpts("-i")
		o.Env = append(o.Env, extra...)
		p := proc.StartStdio(t, o)
		c := client.New(t, p.Conn())
		if _, err := c.ReadGreeting(); err != nil {
			t.Fatal(err)
		}
		return &postSession{c: c, p: p}
	}
	o := e.procOpts("-n")
	o.Env = append(o.Env, extra...)
	p := proc.StartTCP(t, o, e.Listen)
	s := &postSession{c: e.dial(), p: p}
	// Once the sessions of StartTCP's probes have ended (they send QUIT),
	// the session of this client is the daemon's only child.
	waitFor(t, "the session process", func() bool {
		pids := childPids(t, p.Pid())
		if len(pids) != 1 {
			return false
		}
		s.pid = pids[0]
		return true
	})
	t.Cleanup(func() {
		if running(s.pid) {
			syscall.Kill(s.pid, syscall.SIGKILL)
		}
	})
	return s
}

func (s *postSession) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	var err error
	if s.pid != 0 {
		err = syscall.Kill(s.pid, sig)
	} else {
		err = s.p.Signal(sig)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// ended tells whether the session process has ended within d.
func (s *postSession) ended(d time.Duration) bool {
	if s.pid == 0 {
		select {
		case <-s.p.Done():
			return true
		case <-time.After(d):
			return false
		}
	}
	deadline := time.Now().Add(d)
	for running(s.pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

func serviceDiscontinued(line string) bool {
	return strings.HasPrefix(line, "400 ") && strings.Contains(line, "service discontinued")
}

// TestPOSTSignalWindow: a compiled-only hook raises SIGTERM in a POST,
// after the command loop's last look at the stop flag: before the 340 is
// sent ("post-340"; in a daemon session that send then fails, as when the
// signal cuts short a send to a client that doesn't read) or right after
// it, before the alarm for the article is set up ("post-alarm"). That
// set-up cleared the signal's mark and replaced its alarm every second:
// the session waited for the article until ClientTimeout (600 s here),
// with ClientTimeout 0 for as long as the client kept the connection,
// after the daemon had stopped. It must end within a few seconds, with
// "400 ... service discontinued" after the 340; the client sends nothing
// after the POST line.
func TestPOSTSignalWindow(t *testing.T) {
	if os.Getenv("NEWSCACHE_SIGNAL_WINDOW_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_SIGNAL_WINDOW build")
	}
	for _, mode := range []string{"inetd", "daemon"} {
		for _, point := range []string{"post-340", "post-alarm"} {
			for _, timeout := range []int{0, 600} {
				t.Run(fmt.Sprintf("%s/%s/ClientTimeout %d", mode, point, timeout), func(t *testing.T) {
					daemon := mode == "daemon"
					if daemon && runtime.GOOS != "linux" {
						t.Skip("finds the session process in /proc")
					}
					e := newEnv(t)
					e.ClientTimeout = timeout
					s := startPostSession(t, e, daemon, "NEWSCACHE_TEST_SIGTERM_BEFORE="+point)
					if err := s.c.Send("POST\r\n"); err != nil {
						t.Fatal(err)
					}
					lines, err := s.c.ExpectClosed(10 * time.Second)
					if err != nil {
						t.Fatalf("the session still waits for the article 10 s after the signal: %v", err)
					}
					if !s.ended(5 * time.Second) {
						t.Fatal("the session process still runs 5 s after it closed the connection")
					}
					hook := "test hook: SIGTERM in POST before " + point
					for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.p.Stderr(), hook); {
						if time.Now().After(deadline) {
							t.Fatal("test hook did not run; this was not the signal-window case")
						}
						time.Sleep(20 * time.Millisecond)
					}
					if daemon && point == "post-340" {
						// The 340's send failed on the signal (the
						// session then ends without the goodbye, as
						// after any failed send); what was buffered may
						// still go out when the connection closes.
						for _, l := range lines {
							if !strings.HasPrefix(l, "340") && !serviceDiscontinued(l) {
								t.Errorf("after the signal the client got %q, want at most the 340 and 400 service discontinued", lines)
								break
							}
						}
					} else if len(lines) != 2 || !strings.HasPrefix(lines[0], "340") || !serviceDiscontinued(lines[1]) {
						t.Errorf("after the signal the client got %q, want the 340 and then 400 service discontinued", lines)
					}
				})
			}
		}
	}
}

// TestPOSTSIGTERMDuringArticle: SIGTERM while a POST waits for the rest of
// its article ends the session at once with "400 ... service
// discontinued", nothing posted. It answered "400 ... service timed out!"
// and logged "ClientTimeout reached" (ClientTimeout is 600 s here).
func TestPOSTSIGTERMDuringArticle(t *testing.T) {
	for _, mode := range []string{"inetd", "daemon"} {
		t.Run(mode, func(t *testing.T) {
			daemon := mode == "daemon"
			if daemon && runtime.GOOS != "linux" {
				t.Skip("finds the session process in /proc")
			}
			e := newEnv(t)
			e.ClientTimeout = 600
			e.addArticles("test.alpha", 1)
			s := startPostSession(t, e, daemon)
			if code, line := s.c.Cmd("POST"); code != 340 {
				t.Fatalf("POST: %q, want 340", line)
			}
			// part of the article; the rest never comes
			if err := s.c.Send("Newsgroups: test.alpha\r\nFrom: client@newscache.test\r\n"); err != nil {
				t.Fatal(err)
			}
			// let the session get into the article read: the stop must
			// end the read (the "r < 0 && Xsignal" branch after it), not
			// meet the check before it. The log line below tells the two
			// apart in a file-log build. (A stop that lands just before
			// the read starts waiting takes the same branch, which is
			// what this test covers; the wait only orders the two.)
			time.Sleep(300 * time.Millisecond)
			s.signal(t, syscall.SIGTERM)
			lines, err := s.c.ExpectClosed(10 * time.Second)
			if err != nil {
				t.Fatalf("the session still runs 10 s after SIGTERM: %v", err)
			}
			if len(lines) != 1 || !serviceDiscontinued(lines[0]) {
				t.Errorf("after SIGTERM during the article the client got %q, want only 400 service discontinued", lines)
			}
			if !s.ended(5 * time.Second) {
				t.Error("the session process still runs 5 s after it closed the connection")
			}
			mode, err := logMode(e.Bin)
			if err != nil {
				t.Fatal(err)
			}
			// a file-log build must have the line; a syslog build has
			// nothing to check here
			if log, skip, err := readLogFile(mode, filepath.Join(e.LogDir, "newscache.log")); err != nil {
				t.Fatal(err)
			} else if !skip && !strings.Contains(log, "POST: stopped by a signal while reading the article") {
				t.Errorf("the stop did not end the article read (no \"while reading the article\" in the log): this run didn't take the read's stop branch:\n%s", log)
			}
			if n := len(spooledIn(t, e, ".artSpool")); n != 0 {
				t.Errorf("%d articles in the spool, want none", n)
			}
			if n := e.Upstream.Count("POST"); n != 0 {
				t.Errorf("%d POSTs reached the news server, want none", n)
			}
		})
	}
}

// TestSIGTERMDuringCommandDaemon: a daemon session stopped with SIGTERM
// while a command waits for the news server still sends that command's
// reply and then "400 ... service discontinued". The signal sets alarmed,
// and the flush of the reply failed on it: the client got nothing, not
// even the 240 for a post that went to the spool, and the log said
// "can't be written to". The inetd tests didn't see it: their output is
// stdio, which doesn't look at alarmed.
func TestSIGTERMDuringCommandDaemon(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the session process in /proc")
	}
	for _, tc := range []struct {
		name, cmd string
	}{
		{"post", "POST"},
		{"article", "ARTICLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 1)
			upstreamWith(t, e, fakeserver.Options{Deadline: 2 * time.Minute,
				Faults: fakeserver.Faults{Delay: map[string]time.Duration{tc.cmd: time.Minute}}})
			p := e.standalone()
			c := e.dial()
			c.Deadline = 10 * time.Second
			if tc.cmd == "POST" {
				if code, line := c.Cmd("POST"); code != 340 {
					t.Fatalf("POST: %q", line)
				}
				c.Send("Newsgroups: test.alpha\r\nFrom: client@newscache.test\r\nSubject: s\r\n" +
					"Message-ID: <sigterm.daemon@client.test>\r\n\r\nhello\r\n.\r\n")
			} else {
				if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
					t.Fatalf("GROUP: %q", line)
				}
				c.Send("ARTICLE 1\r\n")
			}
			waitFor(t, tc.cmd+" upstream", func() bool { return e.Upstream.Count(tc.cmd) >= 1 })
			s := childPids(t, p.Pid())
			if len(s) != 1 {
				t.Fatalf("%d session processes, want 1", len(s))
			}
			syscall.Kill(s[0], syscall.SIGTERM)
			var got []string
			for {
				_, line, err := c.ReadStatus()
				if err != nil {
					break
				}
				got = append(got, line)
			}
			if len(got) != 2 || !strings.HasPrefix(got[1], "400 ") ||
				!strings.Contains(got[1], "service discontinued") {
				t.Fatalf("after SIGTERM the client got %q, want the command's reply and then 400 service discontinued", got)
			}
			if tc.cmd == "POST" {
				if !strings.HasPrefix(got[0], "240") {
					t.Errorf("POST reply %q, want 240 (the article went to the spool)", got[0])
				}
				if n := len(spooledIn(t, e, ".artSpool")); n != 1 {
					t.Errorf("%d articles in the spool, want 1", n)
				}
			}
		})
	}
}

// TestSIGTERMUpdatenewsPosting: updatenews, stopped while it posts a
// spooled article, ends without a new connection to the news server (no
// retry of the post, no active list afterwards), and the article stays
// in the spool for the next run.
func TestSIGTERMUpdatenewsPosting(t *testing.T) {
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	bin := updatenewsBin(t, e)
	e.ServerOptions = "offline"
	c := e.session()
	if code, line := c.Cmd("POST"); code != 340 {
		t.Fatalf("POST: %q", line)
	}
	if err := c.Send("Newsgroups: test.alpha\r\nFrom: client@newscache.test\r\nSubject: spooled\r\n" +
		"Message-ID: <spooled.term@client.test>\r\n\r\nhello\r\n.\r\n"); err != nil {
		t.Fatal(err)
	}
	if code, line, err := c.ReadStatus(); err != nil || code != 240 {
		t.Fatalf("POST to offline server: %q %v", line, err)
	}
	c.Cmd("QUIT")
	if n := len(spooledIn(t, e, ".artSpool")); n != 1 {
		t.Fatalf("%d spooled articles, want 1", n)
	}

	e.ServerOptions = ""
	upstreamWith(t, e, fakeserver.Options{Deadline: 2 * time.Minute,
		Faults: fakeserver.Faults{Delay: map[string]time.Duration{"POST": time.Minute}}})
	e.writeConf()
	var out bytes.Buffer
	cmd := exec.Command(bin, "-c", e.Conf)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-done
	})
	waitFor(t, "the news server has the POST", func() bool { return e.Upstream.Count("POST") >= 1 })
	accepted := e.Upstream.Accepted()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("updatenews still runs 30 s after SIGTERM")
	}
	if n := e.Upstream.Accepted() - accepted; n != 0 {
		t.Errorf("%d new connections to the news server after SIGTERM, want none\n%s", n, out.String())
	}
	if n := e.Upstream.Count("POST"); n != 1 {
		t.Errorf("the news server got POST %d times, want once", n)
	}
	if n := len(spooledIn(t, e, ".artSpool")); n != 1 {
		t.Errorf("%d spooled articles after SIGTERM, want the one kept", n)
	}
	if n := len(e.Store.Posted()); n != 0 {
		t.Errorf("%d articles posted, want none", n)
	}
}

// TestXoverStalledClientDoesNotHoldGroupLock: a client that asks for a big
// XOVER and then stops reading used to hold the group's shared lock until its
// send timed out (ClientTimeout), and every session that needed the exclusive
// lock - storing an article or an overview record - waited that long. The
// records are now formatted in chunks under a shortened lock.
//
// B stores one article after the other, from A's 224 until A's session has
// ended. A reads nothing, so its session ends only when a send times out,
// ClientTimeout after it blocked: B's stores cover that whole time, with the
// old code one of them waits for the lock until A's session ends. Before, B
// stored one article after a fixed 700 ms, and on a slow machine that could
// be before A's session had blocked: B then passed without testing anything.
func TestXoverStalledClientDoesNotHoldGroupLock(t *testing.T) {
	if _, ok := daemonChildren(os.Getpid()); !ok {
		t.Skip("can't list a process's children (no /proc, no pgrep)")
	}
	const group = "alt.binaries.lockhold"
	e := newEnv(t)
	e.ClientTimeout = 3
	e.Store.AddGenerated(group, "", fakeserver.Generator{Low: 1, High: 40000})
	daemon := e.standalone().Pid()

	// Fill the group's overview first, with a client that reads it all:
	// fetching it holds the group's exclusive lock (freshen), and on a
	// loaded machine that fetch could still run when B asks below.
	w := e.dial()
	w.Deadline = 60 * time.Second
	if code, line := w.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("GROUP (warm-up): %q", line)
	}
	if code, line := w.Cmd("XOVER 1-40000"); code != 224 {
		t.Fatalf("XOVER (warm-up): %q", line)
	}
	if n := len(w.ReadDotLines()); n != 40000 {
		t.Fatalf("XOVER (warm-up): %d records, want 40000", n)
	}
	w.Cmd("QUIT")
	// A's session is then the daemon's only child
	waitForNoLinuxChildren(t, daemon, 10*time.Second)

	a, err := net.Dial("tcp", e.Listen)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.(*net.TCPConn).SetReadBuffer(4096)
	ra := bufio.NewReader(a)
	a.SetDeadline(time.Now().Add(90 * time.Second))
	ra.ReadString('\n')
	io.WriteString(a, "GROUP "+group+"\r\n")
	if l, err := ra.ReadString('\n'); err != nil || !strings.HasPrefix(l, "211") {
		t.Fatalf("GROUP: %q %v", l, err)
	}
	io.WriteString(a, "XOVER 1-40000\r\n")
	if l, err := ra.ReadString('\n'); err != nil || !strings.HasPrefix(l, "224") {
		t.Fatalf("XOVER: %q %v", l, err)
	}
	kids := linuxProcChildren(t, daemon)
	if len(kids) != 1 {
		t.Fatalf("daemon children %v, want only A's session", kids)
	}
	sessionA := kids[0]
	aRunning := func() bool {
		return slices.Contains(linuxProcChildren(t, daemon), sessionA)
	}

	// A reads nothing more. The articles aren't cached yet: each one is
	// fetched and then stored, which needs the group's exclusive lock.
	b := e.dial()
	b.Deadline = 30 * time.Second
	if code, line := b.Cmd("GROUP %s", group); code != 211 {
		t.Fatalf("B GROUP: %q", line)
	}
	start := time.Now()
	var worst time.Duration
	stores := 0
	for n := 1; aRunning(); n++ {
		// a hang guard: A's session ends ClientTimeout after it blocked
		if time.Since(start) > 60*time.Second {
			t.Fatalf("A's session %s still runs after %v", sessionA, time.Since(start).Round(time.Second))
		}
		if n > 40000 {
			t.Fatalf("no uncached article left after %d stores", n-1)
		}
		// pacing only (at most about 1500 stores in A's 3 s): a store that
		// starts while A holds the lock waits until A's session ends
		time.Sleep(2 * time.Millisecond)
		s := time.Now()
		code, line := b.Cmd("ARTICLE %d", n)
		took := time.Since(s)
		if code != 220 {
			t.Fatalf("B ARTICLE %d: %q, want 220", n, line)
		}
		b.ReadDotLines()
		stores++
		worst = max(worst, took)
	}
	if stores == 0 {
		t.Fatalf("A's session %s ended before B stored an article", sessionA)
	}
	t.Logf("A's session ended %v after its XOVER; B stored %d articles meanwhile, the longest wait %v (ClientTimeout %d s)",
		time.Since(start).Round(10*time.Millisecond), stores, worst.Round(10*time.Millisecond), e.ClientTimeout)
	if worst > 1500*time.Millisecond {
		t.Errorf("the second session waited %v for the group lock while the first client stopped reading; the lock is held across the write to the client", worst)
	}
}

// cpuTicks returns the user and system CPU time (clock ticks) of a process.
func cpuTicks(t *testing.T, pid int) int {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndex(s, ") ")+2:])
	var ticks int
	for _, i := range []int{11, 12} { // utime, stime
		n, err := strconv.Atoi(f[i])
		if err != nil {
			t.Fatalf("bad stat %q", s)
		}
		ticks += n
	}
	return ticks
}

// openFds returns the number of the highest descriptor a process has open.
func maxFd(t *testing.T, pid int) int {
	t.Helper()
	ents, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	top := 0
	for _, ent := range ents {
		if n, err := strconv.Atoi(ent.Name()); err == nil && n > top {
			top = n
		}
	}
	return top
}

// TestAcceptOutOfDescriptors: when accept() fails because the daemon has no
// descriptor left, the connection stays queued and poll() reports it again
// at once. The daemon used to spin on it and log a warning for every
// failure. It must wait, log once, and still end at SIGTERM.
func TestAcceptOutOfDescriptors(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	e := newEnv(t)
	// No Username and Groupname: the user lookup would need a descriptor
	// at the start, which the daemon doesn't use afterwards.
	e.writeConf()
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
	start := func(ulimit ...string) (*proc.Process, net.Conn) {
		o := e.procOpts("-n")
		o.Ulimit = ulimit
		p := proc.StartStdio(t, o)
		_ = p.Conn().SetReadDeadline(time.Now().Add(24 * time.Hour))
		go func() { _, _ = io.Copy(io.Discard, p.Conn()) }()
		for i := 0; i < 100; i++ {
			select {
			case <-p.Done():
				return p, nil
			default:
			}
			if c, err := net.DialTimeout("tcp", e.Listen, 250*time.Millisecond); err == nil {
				return p, c
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the daemon did not listen")
		return nil, nil
	}
	first, c := start()
	if c == nil {
		t.Fatal("the daemon did not start")
	}
	c.Close()
	steady := maxFd(t, first.Pid()) + 1
	limit := steady
	first.Stop()

	// Find the limit at which the daemon's descriptors fill it: accept()
	// has none for the client (one more and it works).
	var p *proc.Process
	var conn net.Conn
	for ; limit >= steady-3; limit-- {
		var c net.Conn
		p, c = start(fmt.Sprintf("-n %d", limit))
		if c == nil {
			break
		}
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, err := bufio.NewReader(c).ReadString('\n'); err != nil {
			conn = c
			break
		}
		c.Close()
		p.Stop()
	}
	if conn == nil {
		t.Skip("no limit where the daemon starts but cannot accept")
	}
	defer conn.Close()
	time.Sleep(300 * time.Millisecond)
	before := cpuTicks(t, p.Pid())
	time.Sleep(2500 * time.Millisecond)
	if used := cpuTicks(t, p.Pid()) - before; used > 25 {
		t.Errorf("daemon used %d ticks of CPU in 2.5 s without descriptors: busy loop", used)
	}
	if mode, err := logMode(e.Bin); err == nil && mode != "syslog" {
		log := e.logFile()
		if n := strings.Count(log, "accept failed"); n > 1 {
			t.Errorf("%d \"accept failed\" lines in the log, want 1:\n%s", n, log)
		}
	}
	stopped := time.Now()
	_ = p.Signal(syscall.SIGTERM)
	select {
	case <-p.Done():
		if d := time.Since(stopped); d > 1500*time.Millisecond {
			t.Errorf("SIGTERM took %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Error("the daemon ignores SIGTERM")
	}
}

// sigCaught reports whether a process has a handler for the signal.
func sigCaught(t *testing.T, pid int, sig int) bool {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "SigCgt:"); ok {
			mask, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
			if err != nil {
				t.Fatalf("bad SigCgt line %q", l)
			}
			return mask&(1<<(uint(sig)-1)) != 0
		}
	}
	t.Fatalf("no SigCgt in /proc/%d/status", pid)
	return false
}

// TestSessionSigchldDefault: the master reaps its sessions with a SIGCHLD
// handler (waitpid on any child). A session must not keep it: a helper
// process of a PAM module would lose its exit status to the handler.
func TestSessionSigchldDefault(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	t.Run("inetd", func(t *testing.T) {
		e := newEnv(t)
		p, c := e.sessionProcess()
		if sigCaught(t, p.Pid(), int(syscall.SIGCHLD)) {
			t.Error("inetd session catches SIGCHLD")
		}
		quitSession(t, p, c)
	})
	t.Run("daemon", func(t *testing.T) {
		e := newEnv(t)
		d := e.standalone()
		if !sigCaught(t, d.Pid(), int(syscall.SIGCHLD)) {
			t.Fatal("the master doesn't catch SIGCHLD")
		}
		c := e.dial()
		defer c.Close()
		// The harness's readiness probe sent QUIT, but its session may
		// not have exited yet on a busy machine: wait for this one only.
		if _, err := exec.LookPath("pgrep"); err != nil {
			t.Skipf("pgrep: %v", err)
		}
		var kids []string
		for deadline := time.Now().Add(5 * time.Second); ; {
			out, _ := exec.Command("pgrep", "-P", strconv.Itoa(d.Pid())).Output()
			kids = strings.Fields(string(out))
			if len(kids) == 1 || time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(kids) != 1 {
			t.Fatalf("children of the master: %q, want one session", kids)
		}
		pid, _ := strconv.Atoi(kids[0])
		if sigCaught(t, pid, int(syscall.SIGCHLD)) {
			t.Error("session of the daemon catches SIGCHLD")
		}
	})
}

// TestClientLookupTimeout: the lookup of the client's name ran in the
// session before anything else, with no limit: a client whose reverse
// zone doesn't answer kept a session (one of MaxConnections) without a
// greeting for the resolver's timeouts. It is cut off after 10 seconds,
// or ClientTimeout if that is shorter, and the client goes by its
// address. The test build (NEWSCACHE_TEST_CLIENT_LOOKUP) has a resolver
// that takes as long as a file says.
func TestClientLookupTimeout(t *testing.T) {
	if os.Getenv("NEWSCACHE_CLIENT_LOOKUP_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_CLIENT_LOOKUP build (NEWSCACHE_CLIENT_LOOKUP_TEST=1)")
	}
	e := newEnv(t)
	e.ClientTimeout = 3
	delay := filepath.Join(e.Dir, "lookup-delay")
	t.Setenv("NEWSCACHE_TEST_CLIENT_LOOKUP_DELAY_FILE", delay)
	p := e.standalone()
	defer p.Stop()
	if err := os.WriteFile(delay, []byte("60"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	conn, err := net.DialTimeout("tcp", e.Listen, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("no greeting within 20 s while the name lookup hangs: %v", err)
	}
	if !strings.HasPrefix(line, "200 ") && !strings.HasPrefix(line, "201 ") {
		t.Fatalf("greeting %q", line)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("greeting after %s, want the lookup cut off after ClientTimeout (3 s)", d)
	}
	if _, err := io.WriteString(conn, "QUIT\r\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, "205") {
		t.Fatalf("QUIT: %q %v", line, err)
	}
	if mode, err := logMode(e.Bin); err == nil && mode == "file" {
		e.waitLog("127.0.0.1 name lookup took too long, the address is used")
	}
}

// TestLibwrapClientWithoutName: hosts_ctl got the address as the name of
// a client that has none (or has another's), so LOCAL and KNOWN rules
// matched it, and UNKNOWN and PARANOID rules didn't. The test build
// (NEWSCACHE_TEST_CLIENT_LOOKUP) takes the name from a file: empty is an
// address without a name, "!" a name that isn't the address's.
func TestLibwrapClientWithoutName(t *testing.T) {
	if os.Getenv("NEWSCACHE_LIBWRAP_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_CLIENT_LOOKUP build with libwrap (NEWSCACHE_LIBWRAP_TEST=1)")
	}
	if err := exec.Command("unshare", "-rm", "true").Run(); err != nil {
		t.Skipf("no user and mount namespace here (unshare -rm: %v)", err)
	}
	for _, tc := range []struct {
		rule, addr, name string
		allow            bool // the rule's file: hosts.allow (deny ALL), else hosts.deny
		refused          bool
	}{
		{"LOCAL", "[::1]", "", true, true},
		{"LOCAL", "[::1]", "localhost", true, false},
		{"KNOWN", "127.0.0.1", "", true, true},
		{"KNOWN", "127.0.0.1", "!", true, true},
		{"KNOWN", "127.0.0.1", "host.example", true, false},
		{"UNKNOWN", "127.0.0.1", "", false, true},
		{"UNKNOWN", "127.0.0.1", "host.example", false, false},
		{"PARANOID", "127.0.0.1", "!", false, true},
		{"PARANOID", "127.0.0.1", "", false, false},
		{"127.0.0.1", "127.0.0.1", "", true, false},
	} {
		t.Run(fmt.Sprintf("%s %s name=%q", tc.rule, tc.addr, tc.name), func(t *testing.T) {
			e := newEnv(t)
			_, port, err := net.SplitHostPort(e.Listen)
			if err != nil {
				t.Fatal(err)
			}
			e.Listen = tc.addr + ":" + port
			if tc.addr == "[::1]" { // (the default has only 127.0.0.0/8)
				e.AccessList = accessEntry("::1/128")
			}
			nameFile := filepath.Join(e.Dir, "lookup-name")
			allow, deny := filepath.Join(e.Dir, "allow"), filepath.Join(e.Dir, "deny")
			files := map[string]string{nameFile: tc.name, allow: "", deny: "ALL: " + tc.rule + "\n"}
			if tc.allow {
				files[allow], files[deny] = "ALL: "+tc.rule+"\n", "ALL: ALL\n"
			}
			for f, text := range files {
				if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			e.writeConf()
			conf, err := os.ReadFile(e.Conf)
			if err != nil {
				t.Fatal(err)
			}
			// (root of the namespace: no change of user)
			conf = regexp.MustCompile(`(?m)^(User|Group)name .*$`).ReplaceAll(conf, nil)
			if err := os.WriteFile(e.Conf, conf, 0o644); err != nil {
				t.Fatal(err)
			}
			o := e.procOpts("-n")
			o.Env = append(o.Env, "NEWSCACHE_TEST_CLIENT_LOOKUP_NAME_FILE="+nameFile)
			o.Args = append([]string{"-rm", "/bin/sh", "-c", `mount --bind "$1" /etc/hosts.allow &&
mount --bind "$2" /etc/hosts.deny || exit 99
shift 2; exec "$@"`, "nc", allow, deny, o.Path}, o.Args...)
			o.Path = "unshare"
			p := proc.StartStdio(t, o)
			defer p.Stop()
			var line string
			deadline := time.Now().Add(20 * time.Second)
			for {
				conn, err := net.Dial("tcp", e.Listen)
				if err == nil {
					_ = conn.SetDeadline(deadline)
					line, err = bufio.NewReader(conn).ReadString('\n')
					_ = conn.Close()
					if err != nil {
						t.Fatalf("no greeting: %v", err)
					}
					break
				}
				select {
				case <-p.Done():
					t.Fatalf("daemon exited: %v\n%s", p.Wait(), p.Stderr())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("daemon not ready: %v", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if refused := strings.HasPrefix(line, "502 "); refused != tc.refused {
				t.Errorf("greeting %q, refused %v, want %v", line, refused, tc.refused)
			}
		})
	}
}

// TestClientNameChecked: the name the client's reverse zone gives went
// into X-NNTP-Posting-Host as it was. musl's getnameinfo passes CR and
// LF through, and whoever has an address block runs its reverse zone:
// "\r\n.\r\n" in the name ended a posted article on the news server's
// connection, and the rest was read as commands. A name with a byte a
// host name doesn't have is dropped, and the client goes by its address.
// The test build (NEWSCACHE_TEST_CLIENT_LOOKUP) takes the name from a
// file.
func TestClientNameChecked(t *testing.T) {
	if os.Getenv("NEWSCACHE_CLIENT_LOOKUP_TEST") != "1" {
		t.Skip("requires a NEWSCACHE_TEST_CLIENT_LOOKUP build (NEWSCACHE_CLIENT_LOOKUP_TEST=1)")
	}
	e := newEnv(t)
	e.addArticles("test.alpha", 1)
	nameFile := filepath.Join(e.Dir, "lookup-name")
	t.Setenv("NEWSCACHE_TEST_CLIENT_LOOKUP_NAME_FILE", nameFile)
	p := e.standalone()
	defer p.Stop()
	for i, tc := range []struct{ name, host string }{
		{"good-host_1.example", "good-host_1.example"},
		{"evil\r\n.\r\nQUIT", "127.0.0.1"},
		{"evil.example\r\nX-Forged: 1", "127.0.0.1"},
		{"a b.example", "127.0.0.1"},
		{"h\xc3\xa4st.example", "127.0.0.1"},
	} {
		if err := os.WriteFile(nameFile, []byte(tc.name), 0o644); err != nil {
			t.Fatal(err)
		}
		before := len(e.Upstream.Articles())
		c := e.dial()
		c.Strict = false
		if code, line := c.Cmd("POST"); code != 340 {
			t.Fatalf("%q: POST: %q", tc.name, line)
		}
		c.Send(fmt.Sprintf("From: a@b.test\r\nSubject: s\r\n"+
			"Message-ID: <name.%d@client.test>\r\nNewsgroups: test.alpha\r\n"+
			"\r\nbody\r\n.\r\n", i))
		if code, line, err := c.ReadStatus(); err != nil || code != 240 {
			t.Fatalf("%q: POST: %d %q %v", tc.name, code, line, err)
		}
		c.TryCmd("QUIT")
		posted := e.Upstream.Articles()
		if len(posted) != before+1 {
			t.Fatalf("%q: %d articles reached the upstream, want 1", tc.name, len(posted)-before)
		}
		var hosts []string
		for _, l := range posted[len(posted)-1] {
			if l == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(l), "x-nntp-posting-host:") ||
				strings.HasPrefix(l, "X-Forged") || strings.HasPrefix(l, "QUIT") {
				hosts = append(hosts, l)
			}
		}
		if want := "X-NNTP-Posting-Host: " + tc.host; len(hosts) != 1 || hosts[0] != want {
			t.Errorf("%q: headers upstream %q, want %q", tc.name, hosts, want)
		}
	}
}
