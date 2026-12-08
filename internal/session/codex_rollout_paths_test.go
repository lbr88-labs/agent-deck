package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const rolloutLookupID = "018e0000-1111-7222-8aaa-0123456789ab"

func createLookupRollout(t testing.TB, home, dir, stamp, id string) string {
	t.Helper()
	dir = filepath.Join(home, filepath.FromSlash(dir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+stamp+"-"+id+".jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexRolloutPathSelection(t *testing.T) {
	// CODEX_HOME is a literal directory, not part of a glob pattern.
	home := filepath.Join(t.TempDir(), "work[1]")
	other := t.TempDir()
	createLookupRollout(t, home, "archived_sessions", "z", rolloutLookupID)
	createLookupRollout(t, home, "sessions/2026/06/29", "z", rolloutLookupID)
	createLookupRollout(t, home, "sessions/2026/06/30", "a", rolloutLookupID)
	latest := createLookupRollout(t, home, "sessions/2026/06/30", "b", rolloutLookupID)
	createLookupRollout(t, other, "archived_sessions", "a", rolloutLookupID)
	archive := createLookupRollout(t, other, "archived_sessions", "b", rolloutLookupID)
	for _, tc := range []struct{ home, want string }{{home, latest}, {other, archive}, {home, latest}} {
		if got := codexRolloutPathInHome(" "+strings.ToUpper(rolloutLookupID)+" ", tc.home); got != tc.want {
			t.Fatalf("lookup in %s = %q, want %q", tc.home, got, tc.want)
		}
	}
}

func TestCodexRolloutPathRefresh(t *testing.T) {
	home := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		lookup := func(want string) {
			t.Helper()
			if got := codexRolloutPathInHome(rolloutLookupID, home); got != want {
				t.Fatalf("lookup = %q, want %q", got, want)
			}
		}
		lookup("")
		archived := createLookupRollout(t, home, "archived_sessions", "a", rolloutLookupID)
		lookup(archived)
		active := createLookupRollout(t, home, "sessions/2026/06/30", "a", rolloutLookupID)
		lookup(active)
		if err := os.Remove(active); err != nil {
			t.Fatal(err)
		}
		lookup(archived)
		if err := os.Remove(archived); err != nil {
			t.Fatal(err)
		}
		lookup("")
		// An import into an old date need not affect the newest date directory.
		old := createLookupRollout(t, home, "sessions/2026/05/01", "z", rolloutLookupID)
		time.Sleep(time.Minute)
		lookup(old)
	})
}

func TestCodexRolloutPathConcurrentLookups(t *testing.T) {
	home := t.TempDir()
	want := createLookupRollout(t, home, "sessions/2026/06/30", "a", rolloutLookupID)
	var wg sync.WaitGroup
	for n := range 24 {
		wg.Go(func() {
			id, path := rolloutLookupID, want
			if n%2 == 1 {
				id, path = fmt.Sprintf("018e0000-1111-7222-8aaa-%012x", n), ""
			}
			if got := codexRolloutPathInHome(id, home); got != path {
				t.Errorf("lookup(%s) = %q, want %q", id, got, path)
			}
		})
	}
	wg.Wait()
}

func BenchmarkCodexRolloutPathLookup(b *testing.B) {
	home := b.TempDir()
	var ids [64]string
	for n := range ids {
		ids[n] = fmt.Sprintf("018e0000-1111-7222-8aaa-%012x", n)
		createLookupRollout(b, home, fmt.Sprintf("sessions/2026/06/%02d", n%8+1), "a", ids[n])
	}
	naive := func(id, home string) string {
		for _, dir := range []string{"sessions/*/*/*", "archived_sessions"} {
			paths, _ := filepath.Glob(filepath.Join(home, dir, "rollout-*-"+id+".jsonl"))
			if len(paths) > 0 {
				return paths[len(paths)-1]
			}
		}
		return ""
	}
	for _, impl := range []struct {
		name   string
		lookup func(string, string) string
	}{{"glob", naive}, {"indexed", codexRolloutPathInHome}} {
		b.Run(impl.name+"/hit", func(b *testing.B) {
			for n := 0; b.Loop(); n++ {
				if impl.lookup(ids[n%len(ids)], home) == "" {
					b.Fatal("missing fixture")
				}
			}
		})
		b.Run(impl.name+"/miss", func(b *testing.B) {
			for b.Loop() {
				if impl.lookup(rolloutLookupID, home) != "" {
					b.Fatal("unexpected fixture")
				}
			}
		})
	}
}
