package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// A home snapshot covers misses as well as hits without remembering queried IDs.
// Periodically revisit older dates for imports, moves and new duplicates.
const codexRolloutPathTTL = 15 * time.Second

var codexRolloutPathIndexes sync.Map // absolute Codex home -> *codexRolloutPathIndex

type codexRolloutPathIndex struct {
	mu      sync.Mutex
	expires time.Time
	paths   map[string]string
	archive string
	hotDirs map[string]time.Time
}

func lookupCodexRolloutPath(home, id string) string {
	if !filepath.IsAbs(home) {
		var err error
		if home, err = filepath.Abs(home); err != nil {
			return ""
		}
	}
	home = filepath.Clean(home)
	v, ok := codexRolloutPathIndexes.Load(home)
	if !ok {
		v, _ = codexRolloutPathIndexes.LoadOrStore(home, &codexRolloutPathIndex{})
	}
	index := v.(*codexRolloutPathIndex)
	// Serialize rebuilds only within this home; other profiles remain independent.
	index.mu.Lock()
	defer index.mu.Unlock()
	if path := index.paths[id]; time.Now().Before(index.expires) && index.fresh(path) {
		return path
	}
	index.paths = make(map[string]string)
	index.hotDirs = make(map[string]time.Time)
	index.archive = filepath.Join(home, "archived_sessions")
	index.scan(filepath.Join(home, "sessions"), 3, true)
	index.scan(index.archive, 0, true)
	index.expires = time.Now().Add(codexRolloutPathTTL)
	return index.paths[id]
}

func (index *codexRolloutPathIndex) fresh(path string) bool {
	if path != "" {
		if _, err := os.Lstat(path); err != nil {
			return false
		}
		if filepath.Dir(path) != index.archive {
			return true
		}
	}
	// A miss or archived result must not hide a newly opened conversation.
	// Just check the archive and newest year/month/day branch, including its
	// parents so the next day's first rollout invalidates the snapshot too.
	for dir, stamp := range index.hotDirs {
		if !rolloutDirModTime(dir).Equal(stamp) {
			return false
		}
	}
	return true
}

func rolloutDirModTime(dir string) time.Time {
	if info, err := os.Stat(dir); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func (index *codexRolloutPathIndex) scan(dir string, depth int, hot bool) {
	if hot {
		index.hotDirs[dir] = rolloutDirModTime(dir)
	}
	entries, _ := os.ReadDir(dir)
	// ReadDir sorts names. Visit the newest branch and archive duplicates first.
	for _, entry := range slices.Backward(entries) {
		name := entry.Name()
		if depth > 0 {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				index.scan(filepath.Join(dir, name), depth-1, hot)
				hot = false
			}
			continue
		}
		base, ok := strings.CutSuffix(name, ".jsonl")
		start := len(base) - 36 // trailing UUID in rollout-<stamp>-<uuid>.jsonl
		if !ok || start < len("rollout--") || !strings.HasPrefix(base, "rollout-") || base[start-1] != '-' {
			continue
		}
		id := base[start:]
		path := filepath.Join(dir, name)
		// Active matches always win. Within each store the old lookup chose
		// the lexicographically greatest full path, not the newest mtime.
		if prev := index.paths[id]; prev == "" || (dir != index.archive && path > prev) {
			index.paths[id] = path
		}
	}
}
