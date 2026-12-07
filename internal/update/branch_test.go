package update

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	branchTestCurrent = "1111111234567890111111123456789011111112"
	branchTestHead    = "abcdef1234567890abcdef1234567890abcdef12"
	branchTestOther   = "2222222345678901222222234567890122222223"
)

func branchTestAPI(t *testing.T, handler http.Handler) {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv(SkipUpdateCheckEnv, "")
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	origURL := apiBaseURL
	apiBaseURL = srv.URL
	t.Cleanup(func() { apiBaseURL = origURL })
}

func branchTestCompare(w http.ResponseWriter, status string, ahead, behind int, base, mergeBase string) {
	fmt.Fprintf(w, `{"status":%q,"ahead_by":%d,"behind_by":%d,"base_commit":{"sha":%q},"merge_base_commit":{"sha":%q}}`, status, ahead, behind, base, mergeBase)
}

func TestNormalizeUpdateChannelDefaultsToReleaseAndAcceptsBranch(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "default", input: "", want: UpdateChannelRelease},
		{name: "release", input: "release", want: UpdateChannelRelease},
		{name: "branch", input: "branch", want: UpdateChannelBranch},
		{name: "trims and lowercases", input: " Branch ", want: UpdateChannelBranch},
		{name: "invalid", input: "nightly", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeUpdateChannel(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCommitMatchesAcceptsFullOrShortSHA(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    bool
	}{
		{
			name:    "full match",
			current: "abcdef1234567890",
			latest:  "abcdef1234567890",
			want:    true,
		},
		{
			name:    "current short prefix",
			current: "abcdef1",
			latest:  "abcdef1234567890",
			want:    true,
		},
		{
			name:    "latest short prefix",
			current: "abcdef1234567890",
			latest:  "abcdef1",
			want:    true,
		},
		{
			name:    "too short prefix is not trusted",
			current: "abc",
			latest:  "abcdef1234567890",
			want:    false,
		},
		{
			name:    "different",
			current: "abcdef1234567890",
			latest:  "1111111234567890",
			want:    false,
		},
		{
			name:    "missing current",
			current: "",
			latest:  "abcdef1234567890",
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CommitMatches(tt.current, tt.latest))
		})
	}
}

func TestCheckBranchUpdateUsesConfiguredRepoAndBranch(t *testing.T) {
	require.NoError(t, SetGitHubRepo("lbr88/agent-deck"))
	t.Cleanup(func() { require.NoError(t, SetGitHubRepo("")) })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/lbr88/agent-deck/commits/main", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"sha":%q,"html_url":%q}`, branchTestHead, "https://github.com/lbr88/agent-deck/commit/"+branchTestHead)
	})
	mux.HandleFunc("GET /repos/lbr88/agent-deck/compare/"+branchTestCurrent+"..."+branchTestHead, func(w http.ResponseWriter, _ *http.Request) {
		branchTestCompare(w, "ahead", 1, 0, branchTestCurrent, branchTestCurrent)
	})
	branchTestAPI(t, mux)
	isolateUpdatePaths(t)

	info, err := CheckBranchUpdate(branchTestCurrent, "main", true)
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.True(t, info.Available)
	assert.Equal(t, "lbr88/agent-deck", info.Repo)
	assert.Equal(t, "main", info.Branch)
	assert.Equal(t, branchTestCurrent, info.CurrentCommit)
	assert.Equal(t, branchTestHead, info.LatestCommit)
	assert.Equal(t, "https://github.com/lbr88/agent-deck/commit/"+branchTestHead, info.CommitURL)
}

func TestCheckBranchUpdateReportsLatestWhenCommitMatches(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+GitHubRepo+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, branchTestHead)
	})
	branchTestAPI(t, mux)
	isolateUpdatePaths(t)

	info, err := CheckBranchUpdate("abcdef1", "main", true)
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.False(t, info.Available)
	assert.Equal(t, branchTestHead, info.LatestCommit)
}

func TestCheckBranchUpdateRefusesUnsafeAncestry(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     string
		ahead      int
		behind     int
		mergeBase  string
		httpStatus int
	}{
		{name: "branch behind installed", status: "behind", behind: 1},
		{name: "branch diverged", status: "diverged", ahead: 2, behind: 1},
		{name: "comparison unavailable", httpStatus: http.StatusNotFound},
		{name: "unrecognized comparison", status: "unknown"},
		{name: "contradictory comparison", status: "ahead", ahead: 1, behind: 1, mergeBase: branchTestCurrent},
		{name: "wrong merge base", status: "ahead", ahead: 1, mergeBase: branchTestOther},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateUpdatePaths(t)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/"+GitHubRepo+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"sha":%q}`, branchTestHead)
			})
			mux.HandleFunc("GET /repos/"+GitHubRepo+"/compare/"+branchTestCurrent+"..."+branchTestHead, func(w http.ResponseWriter, _ *http.Request) {
				if tt.httpStatus != 0 {
					w.WriteHeader(tt.httpStatus)
					return
				}
				branchTestCompare(w, tt.status, tt.ahead, tt.behind, branchTestCurrent, tt.mergeBase)
			})
			branchTestAPI(t, mux)

			info, err := CheckBranchUpdate(branchTestCurrent, "main", true)
			require.Error(t, err)
			assert.False(t, info.Available)
		})
	}
}

func TestCheckBranchUpdateCacheRequiresProofForCurrentCommit(t *testing.T) {
	isolateUpdatePaths(t)
	require.NoError(t, saveCache(&UpdateCache{
		CheckedAt:     time.Now(),
		Channel:       UpdateChannelBranch,
		Repo:          GitHubRepo,
		Branch:        "main",
		CurrentCommit: branchTestCurrent,
		LatestCommit:  branchTestHead,
	}))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+GitHubRepo+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, branchTestHead)
	})
	mux.HandleFunc("GET /repos/"+GitHubRepo+"/compare/"+branchTestCurrent+"..."+branchTestHead, func(w http.ResponseWriter, _ *http.Request) {
		branchTestCompare(w, "behind", 0, 1, branchTestCurrent, branchTestHead)
	})
	mux.HandleFunc("GET /repos/"+GitHubRepo+"/compare/"+branchTestOther+"..."+branchTestHead, func(w http.ResponseWriter, _ *http.Request) {
		branchTestCompare(w, "ahead", 1, 0, branchTestOther, branchTestOther)
	})
	branchTestAPI(t, mux)

	info, err := CheckBranchUpdate(branchTestCurrent, "main", false)
	require.Error(t, err, "legacy cache must not advertise an older commit")
	assert.False(t, info.Available)

	info, err = CheckBranchUpdate(branchTestOther, "main", false)
	require.NoError(t, err)
	assert.True(t, info.Available)

	t.Run("same commit can reuse the proof without GitHub", func(t *testing.T) {
		branchTestAPI(t, http.NotFoundHandler())
		info, err := CheckBranchUpdate(branchTestOther, "main", false)
		require.NoError(t, err)
		assert.True(t, info.Available)
	})

	info, err = CheckBranchUpdate(branchTestCurrent, "main", false)
	require.Error(t, err, "proof is only valid for the installed commit that was compared")
	assert.False(t, info.Available)

	info, err = CheckBranchUpdate("", "main", false)
	require.Error(t, err, "an unknown installed commit must never advertise an update")
	assert.False(t, info.Available)
}

func branchTestApplyAPI(t *testing.T, current, target, status string, ahead, behind int) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/"+GitHubRepo+"/compare/"+current+"..."+target, func(w http.ResponseWriter, _ *http.Request) {
		branchTestCompare(w, status, ahead, behind, current, current)
	})
	branchTestAPI(t, mux)
}

func TestPerformBranchUpdateRefusesNonForwardTarget(t *testing.T) {
	for _, tt := range []struct {
		name    string
		current string
		status  string
		behind  int
	}{
		{name: "behind", current: branchTestCurrent, status: "behind", behind: 1},
		{name: "diverged", current: branchTestCurrent, status: "diverged", behind: 1},
		{name: "unknown ancestry", current: branchTestCurrent, status: "unknown"},
		{name: "unknown installed commit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oldBinary := []byte("old-agent-deck")
			execPath := selfUpdateTestTarget(t, oldBinary)
			branchTestApplyAPI(t, tt.current, branchTestHead, tt.status, 0, tt.behind)

			origBuilder := branchSourceBuilder
			branchSourceBuilder = func(*BranchUpdateInfo, string) ([]byte, error) {
				t.Error("unsafe target must be refused before building")
				return []byte("unsafe"), nil
			}
			t.Cleanup(func() { branchSourceBuilder = origBuilder })

			err := PerformBranchUpdate(&BranchUpdateInfo{
				Available:     true,
				Repo:          GitHubRepo,
				Branch:        "main",
				CurrentCommit: tt.current,
				LatestCommit:  branchTestHead,
			})
			require.Error(t, err)
			installed, err := os.ReadFile(execPath)
			require.NoError(t, err)
			assert.Equal(t, oldBinary, installed)
		})
	}
}

func TestPerformBranchUpdateVerifiesBuiltRevision(t *testing.T) {
	oldBinary := []byte("old-agent-deck")
	execPath := selfUpdateTestTarget(t, oldBinary)

	source := t.TempDir()
	run := func(dir, program string, args ...string) string {
		t.Helper()
		cmd := exec.Command(program, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s %v: %s", program, args, out)
		return strings.TrimSpace(string(out))
	}
	run(source, "git", "init", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.test/agent-deck\n\ngo 1.26\n"), 0o644))
	mainDir := filepath.Join(source, "cmd", "agent-deck")
	require.NoError(t, os.MkdirAll(mainDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mainDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))
	run(source, "git", "add", ".")
	run(source, "git", "-c", "user.name=Updater Test", "-c", "user.email=updater@example.test", "commit", "-m", "Build candidate")
	target := run(source, "git", "rev-parse", "HEAD")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+source+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/"+GitHubRepo+".git")
	t.Setenv("GOWORK", "off")

	info := &BranchUpdateInfo{
		Repo:          GitHubRepo,
		Branch:        "main",
		CurrentCommit: branchTestCurrent,
		LatestCommit:  target,
	}
	branchTestApplyAPI(t, branchTestCurrent, target, "ahead", 1, 0)
	require.NoError(t, PerformBranchUpdate(info))
	newBinary, err := os.ReadFile(execPath)
	require.NoError(t, err)
	require.NotEqual(t, oldBinary, newBinary)

	t.Run("branch moved", func(t *testing.T) {
		run(source, "git", "-c", "user.name=Updater Test", "-c", "user.email=updater@example.test", "commit", "--allow-empty", "-m", "Move branch")
		require.Error(t, PerformBranchUpdate(info))
		installed, err := os.ReadFile(execPath)
		require.NoError(t, err)
		require.Equal(t, newBinary, installed)
	})

	t.Run("builder returned different revision", func(t *testing.T) {
		branchTestApplyAPI(t, target, branchTestOther, "ahead", 1, 0)
		origBuilder := branchSourceBuilder
		branchSourceBuilder = func(*BranchUpdateInfo, string) ([]byte, error) { return newBinary, nil }
		t.Cleanup(func() { branchSourceBuilder = origBuilder })
		require.Error(t, PerformBranchUpdate(&BranchUpdateInfo{
			Repo:          GitHubRepo,
			Branch:        "main",
			CurrentCommit: target,
			LatestCommit:  branchTestOther,
		}))
		installed, err := os.ReadFile(execPath)
		require.NoError(t, err)
		require.Equal(t, newBinary, installed)
	})
}

func TestPerformBranchUpdateBuildFailureLeavesBinaryUntouched(t *testing.T) {
	oldBinary := []byte("old-agent-deck")
	execPath := selfUpdateTestTarget(t, oldBinary)

	branchTestApplyAPI(t, branchTestCurrent, branchTestHead, "ahead", 1, 0)

	origBuilder := branchSourceBuilder
	branchSourceBuilder = func(info *BranchUpdateInfo, tempDir string) ([]byte, error) {
		return nil, errors.New("build failed")
	}
	t.Cleanup(func() { branchSourceBuilder = origBuilder })

	err := PerformBranchUpdate(&BranchUpdateInfo{
		Repo:          GitHubRepo,
		Branch:        "main",
		CurrentCommit: branchTestCurrent,
		LatestCommit:  branchTestHead,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "build failed")

	installed, readErr := os.ReadFile(execPath)
	require.NoError(t, readErr)
	assert.Equal(t, oldBinary, installed)
}
