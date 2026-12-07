package update

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	UpdateChannelRelease = "release"
	UpdateChannelBranch  = "branch"
	DefaultUpdateBranch  = "main"
)

const (
	branchAhead    = "ahead"
	branchBehind   = "behind"
	branchDiverged = "diverged"
)

func isBranchCommitSHA(commit string, minLength int) bool {
	return len(commit) >= minLength && len(commit) <= 40 &&
		strings.Trim(commit, "0123456789abcdef") == ""
}

type BranchHead struct {
	Repo    string
	Branch  string
	SHA     string
	HTMLURL string
}

type BranchUpdateInfo struct {
	Available     bool
	Repo          string
	Branch        string
	CurrentCommit string
	LatestCommit  string
	CommitURL     string
}

type BranchSourceBuilder func(info *BranchUpdateInfo, tempDir string) ([]byte, error)

var branchSourceBuilder BranchSourceBuilder = buildBranchSource

func NormalizeUpdateChannel(channel string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "", UpdateChannelRelease:
		return UpdateChannelRelease, nil
	case UpdateChannelBranch:
		return UpdateChannelBranch, nil
	default:
		return "", fmt.Errorf("invalid update channel %q; expected %q or %q", channel, UpdateChannelRelease, UpdateChannelBranch)
	}
}

func NormalizeUpdateBranch(branch string) string {
	trimmed := strings.TrimSpace(branch)
	if trimmed == "" {
		return DefaultUpdateBranch
	}
	return trimmed
}

func BranchVersion(branch string) string {
	name := NormalizeUpdateBranch(branch)
	replacer := strings.NewReplacer("/", "-", "\\", "-", " ", "-")
	return "branch-" + replacer.Replace(name)
}

func CommitMatches(current, latest string) bool {
	current = strings.ToLower(strings.TrimSpace(current))
	latest = strings.ToLower(strings.TrimSpace(latest))
	if current == "" || latest == "" {
		return false
	}
	if current == latest {
		return true
	}
	if len(current) >= 7 && strings.HasPrefix(latest, current) {
		return true
	}
	if len(latest) >= 7 && strings.HasPrefix(current, latest) {
		return true
	}
	return false
}

func ShortCommit(commit string) string {
	commit = strings.TrimSpace(commit)
	if len(commit) <= 12 {
		if commit == "" {
			return "unknown"
		}
		return commit
	}
	return commit[:12]
}

func FetchBranchHead(branch string) (*BranchHead, error) {
	branch = NormalizeUpdateBranch(branch)
	apiURL := fmt.Sprintf("%s/repos/%s/commits/%s", apiBaseURL, ConfiguredGitHubRepo(), url.PathEscape(branch))

	resp, authed, err := githubAPIGet(apiURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch branch %s: %w", branch, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("branch %s not found on GitHub repo %s", branch, ConfiguredGitHubRepo())
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden && !authed {
			return nil, fmt.Errorf("GitHub API rate limit exceeded fetching branch %s (anonymous limit is 60/hour). Set GITHUB_TOKEN or install/login with the gh CLI to authenticate", branch)
		}
		return nil, fmt.Errorf("GitHub API returned status %d for branch %s", resp.StatusCode, branch)
	}

	var payload struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("failed to parse branch %s: %w", branch, err)
	}
	sha := strings.ToLower(strings.TrimSpace(payload.SHA))
	if !isBranchCommitSHA(sha, 40) {
		return nil, fmt.Errorf("branch %s response did not include a full commit SHA", branch)
	}

	return &BranchHead{
		Repo:    ConfiguredGitHubRepo(),
		Branch:  branch,
		SHA:     sha,
		HTMLURL: payload.HTMLURL,
	}, nil
}

// Compare the checked commit IDs, not the mutable branch ref. Only an ahead
// result with the installed commit as the merge base proves a forward update.
func fetchBranchComparison(info *BranchUpdateInfo) (string, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=1",
		apiBaseURL, info.Repo, info.CurrentCommit, info.LatestCommit)
	resp, authed, err := githubAPIGet(apiURL)
	if err != nil {
		return "", fmt.Errorf("cannot verify branch update ancestry: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cannot verify branch update ancestry: %w", rateLimitError(resp.StatusCode, authed))
	}

	var comparison struct {
		Status   string `json:"status"`
		AheadBy  int    `json:"ahead_by"`
		BehindBy *int   `json:"behind_by"`
		Base     struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&comparison); err != nil {
		return "", fmt.Errorf("cannot parse branch update ancestry: %w", err)
	}
	switch comparison.Status {
	case branchAhead:
		if comparison.AheadBy > 0 && comparison.BehindBy != nil && *comparison.BehindBy == 0 &&
			isBranchCommitSHA(comparison.Base.SHA, 40) && CommitMatches(info.CurrentCommit, comparison.Base.SHA) &&
			comparison.MergeBase.SHA == comparison.Base.SHA {
			return branchAhead, nil
		}
	case branchBehind, branchDiverged:
		return comparison.Status, nil
	}
	return "", fmt.Errorf("cannot verify branch update ancestry: inconclusive comparison for %s → %s",
		ShortCommit(info.CurrentCommit), ShortCommit(info.LatestCommit))
}

func branchUpdateRefusal(info *BranchUpdateInfo, comparison string) error {
	return fmt.Errorf("refusing branch update: %s (%s) is %s relative to installed commit %s",
		info.Branch, ShortCommit(info.LatestCommit), comparison, ShortCommit(info.CurrentCommit))
}

func CheckBranchUpdate(currentCommit, branch string, forceCheck bool) (*BranchUpdateInfo, error) {
	branch = NormalizeUpdateBranch(branch)
	info := &BranchUpdateInfo{
		Repo:          ConfiguredGitHubRepo(),
		Branch:        branch,
		CurrentCommit: strings.ToLower(strings.TrimSpace(currentCommit)),
	}

	if isUpdateCheckSkipped() {
		return info, nil
	}
	if !isBranchCommitSHA(info.CurrentCommit, 7) {
		return info, fmt.Errorf("cannot verify branch update ancestry: installed commit is unknown")
	}

	if !forceCheck {
		cache, err := loadCache()
		if err == nil && cacheMatchesBranch(cache, branch) && time.Since(cache.CheckedAt) < checkInterval &&
			cache.CurrentCommit == info.CurrentCommit && isBranchCommitSHA(cache.LatestCommit, 40) {
			info.LatestCommit = cache.LatestCommit
			info.CommitURL = cache.CommitURL
			if CommitMatches(info.CurrentCommit, info.LatestCommit) {
				return info, nil
			}
			switch cache.BranchComparison {
			case branchAhead:
				info.Available = true
				return info, nil
			case branchBehind, branchDiverged:
				return info, branchUpdateRefusal(info, cache.BranchComparison)
			}
		}
	}

	head, err := FetchBranchHead(branch)
	if err != nil {
		return info, err
	}

	info.Repo = head.Repo
	info.Branch = head.Branch
	info.LatestCommit = head.SHA
	info.CommitURL = head.HTMLURL
	var comparison string
	if !CommitMatches(info.CurrentCommit, info.LatestCommit) {
		comparison, err = fetchBranchComparison(info)
		if err != nil {
			return info, err
		}
	}

	_ = saveCache(&UpdateCache{
		CheckedAt:        time.Now(),
		Channel:          UpdateChannelBranch,
		Repo:             info.Repo,
		Branch:           info.Branch,
		CurrentCommit:    info.CurrentCommit,
		LatestCommit:     info.LatestCommit,
		CommitURL:        info.CommitURL,
		BranchComparison: comparison,
	})
	if comparison == branchBehind || comparison == branchDiverged {
		return info, branchUpdateRefusal(info, comparison)
	}
	info.Available = comparison == branchAhead

	return info, nil
}

func PerformBranchUpdate(info *BranchUpdateInfo) error {
	if info == nil {
		return fmt.Errorf("branch update info is required")
	}
	target := *info
	target.CurrentCommit = strings.ToLower(strings.TrimSpace(target.CurrentCommit))
	target.LatestCommit = strings.ToLower(strings.TrimSpace(target.LatestCommit))
	target.Branch = NormalizeUpdateBranch(target.Branch)
	target.Repo = strings.TrimSpace(target.Repo)
	if target.Repo == "" {
		target.Repo = ConfiguredGitHubRepo()
	}
	if !isBranchCommitSHA(target.CurrentCommit, 7) || !isBranchCommitSHA(target.LatestCommit, 40) {
		return fmt.Errorf("cannot verify branch update ancestry: installed or target commit is unknown")
	}
	if CommitMatches(target.CurrentCommit, target.LatestCommit) {
		return fmt.Errorf("branch update target is already installed (%s)", ShortCommit(target.LatestCommit))
	}
	// Do not trust Available or a cached comparison at install time.
	comparison, err := fetchBranchComparison(&target)
	if err != nil {
		return err
	}
	if comparison != branchAhead {
		return branchUpdateRefusal(&target, comparison)
	}

	execPath, upgradeCmd, managed, err := detectHomebrewManagedInstall()
	if err != nil {
		return fmt.Errorf("failed to detect install type: %w", err)
	}
	if managed {
		return fmt.Errorf("homebrew-managed install detected at %s; use `%s`", execPath, upgradeCmd)
	}

	tempDir, err := os.MkdirTemp("", "agent-deck-branch-update-*")
	if err != nil {
		return fmt.Errorf("failed to create update temp dir: %w", err)
	}
	defer os.RemoveAll(tempDir)

	binaryData, err := branchSourceBuilder(&target, tempDir)
	if err != nil {
		return err
	}
	if err := verifyBranchBinary(binaryData, target.LatestCommit); err != nil {
		return err
	}

	return installSelfUpdateBinary(execPath, binaryData)
}

// Read the compiler's VCS stamp, not main.Commit, which is an input to
// the build and can report the expected SHA even when the checkout is wrong.
func verifyBranchBinary(binaryData []byte, target string) error {
	info, err := buildinfo.Read(bytes.NewReader(binaryData))
	if err != nil {
		return fmt.Errorf("cannot verify branch build commit: %w", err)
	}
	var revision, modified string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if revision != target || modified != "false" {
		return fmt.Errorf("branch build does not match checked commit %s (built %s, modified=%q)",
			ShortCommit(target), ShortCommit(revision), modified)
	}
	return nil
}

func buildBranchSource(info *BranchUpdateInfo, tempDir string) ([]byte, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, fmt.Errorf("git is required for branch updates: %w", err)
	}
	if _, err := exec.LookPath("go"); err != nil {
		return nil, fmt.Errorf("go is required for branch updates: %w", err)
	}

	repo, branch := info.Repo, info.Branch
	sourceDir := filepath.Join(tempDir, "source")
	outputPath := filepath.Join(tempDir, "agent-deck")
	repoURL := "https://github.com/" + repo + ".git"

	fmt.Printf("Fetching %s branch %s...\n", repo, branch)
	if err := runUpdateCommand(tempDir, "git", "clone", "--depth", "1", "--branch", branch, "--", repoURL, sourceDir); err != nil {
		return nil, err
	}
	cmd := exec.Command("git", "rev-parse", "--verify", "HEAD")
	cmd.Dir = sourceDir
	head, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cannot verify cloned branch head: %w", err)
	}
	if sha := strings.TrimSpace(string(head)); sha != info.LatestCommit {
		return nil, fmt.Errorf("branch %s moved from %s to %s; check for updates again",
			branch, ShortCommit(info.LatestCommit), ShortCommit(sha))
	}

	fmt.Printf("Building %s at %s...\n", BranchVersion(branch), ShortCommit(info.LatestCommit))
	ldflags := fmt.Sprintf("-X main.Version=%s -X main.Commit=%s", BranchVersion(branch), info.LatestCommit)
	if err := runUpdateCommand(sourceDir, "go", "build", "-buildvcs=true", "-ldflags", ldflags, "-o", outputPath, "./cmd/agent-deck"); err != nil {
		return nil, err
	}

	binaryData, err := os.ReadFile(outputPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read built binary: %w", err)
	}
	return binaryData, nil
}

func runUpdateCommand(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(out))
		if text == "" {
			return fmt.Errorf("%s failed: %w", name, err)
		}
		return fmt.Errorf("%s failed: %w\n%s", name, err, text)
	}
	return nil
}

func cacheMatchesBranch(cache *UpdateCache, branch string) bool {
	if cache == nil {
		return false
	}
	if cache.Channel != UpdateChannelBranch {
		return false
	}
	if !cacheMatchesConfiguredRepo(cache) {
		return false
	}
	return NormalizeUpdateBranch(cache.Branch) == NormalizeUpdateBranch(branch)
}
