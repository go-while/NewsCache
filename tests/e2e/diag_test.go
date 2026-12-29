package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewscachecleanKeepsAccessTimeOld(t *testing.T) {
	e := newEnv(t)
	clean := filepath.Join(filepath.Dir(e.Bin), "newscacheclean")
	if _, err := os.Stat(clean); err != nil {
		t.Skipf("newscacheclean not found next to %s", e.Bin)
	}
	e.addArticles("test.alpha", 1)
	p, c := e.sessionProcess()
	_ = p
	c.Cmd("GROUP test.alpha")
	if code, line := c.Cmd("ARTICLE 1"); code != 220 {
		t.Fatalf("ARTICLE 1: %q", line)
	}
	c.ReadDotLines()
	c.Cmd("QUIT")
	db := filepath.Join(e.Spool, "test", "alpha", ".db")
	atime := time.Now().Add(-60 * 24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(db, atime, atime.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	werr := p.Wait()
	if st, err := os.Stat(db); err == nil && !st.ModTime().Equal(atime.Add(-time.Hour)) {
		t.Errorf("after the session's end (%v): mtime %v, want %v", werr, st.ModTime(), atime.Add(-time.Hour))
	}
	e.Extra = "SpoolSize 1048576"
	e.writeConf()
	const marker = "---------------- Purge table ----------------"
	want := fmt.Sprintf("./test/alpha/.db %d ", atime.Unix())
	for run := 1; run <= 2; run++ {
		out, err := exec.Command(clean, "-c", e.Conf, "-p").CombinedOutput()
		if err != nil {
			t.Fatalf("newscacheclean: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), marker) || !strings.Contains(string(out), want) {
			t.Errorf("run %d: the purge table lacks %q:\n%s", run, want, out)
		}
	}
}
