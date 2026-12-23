package e2e

import (
	"testing"

	"github.com/go-while/nntp-testkit/fakeserver"
)

// TestUpstreamUnknownCommand400: a news server that answers commands it
// doesn't know with 400 and goes on. NewsCache took each 400 to OVER for a
// close, connected again until the retries ran out, and the client got no
// overview: XOVER was never tried. Now a 400 on a new connection too means
// "not supported", as 500 does; and after a login no OVER is sent at all
// to a server whose CAPABILITIES doesn't list it.
func TestUpstreamUnknownCommand400(t *testing.T) {
	unknown := []string{"400 Unrecognized command"}
	for _, tc := range []struct {
		name  string
		lines string // server options
		login bool
		caps  []string
		overs int
	}{
		{"no login", "", false, unknown, 2},
		{"no login, Retries 0", "    Retries 0", false, unknown, 1},
		{"login, no CAPABILITIES", "", true, unknown, 2},
		{"login, OVER not listed", "", true, []string{"101 capabilities", "VERSION 2", "READER", "POST", "XHDR", "."}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addArticles("test.alpha", 3)
			o := fakeserver.Options{Faults: fakeserver.Faults{Override: map[string][]string{
				"OVER": unknown, "LISTGROUP": unknown, "CAPABILITIES": tc.caps}}}
			e.ServerLines = tc.lines
			if tc.login {
				o.StoreOpts = fakeserver.StoreOptions{User: "tester", Pass: "secret"}
				e.ServerLines = "    User tester\n    Password secret"
			}
			upstreamWith(t, e, o)
			c := e.session()
			if code, line := c.Cmd("GROUP test.alpha"); code != 211 {
				t.Fatalf("GROUP: %q", line)
			}
			if code, line := c.Cmd("LISTGROUP test.alpha 1-3"); code != 211 {
				t.Errorf("LISTGROUP 1-3: %q, want 211", line)
			} else if l := c.ReadDotLines(); len(l) != 3 {
				t.Errorf("LISTGROUP 1-3: %q, want 3 numbers", l)
			}
			wantNumbers(t, "XOVER 1-3", xover(t, c, 1, 3), 1, 2, 3)
			c.Cmd("QUIT")
			if n := e.Upstream.Count("OVER"); n != tc.overs {
				t.Errorf("the news server got %d OVER, want %d", n, tc.overs)
			}
			if n := e.Upstream.Count("LISTGROUP"); n > 2 {
				t.Errorf("the news server got %d LISTGROUP, want 2 at most", n)
			}
		})
	}
}
