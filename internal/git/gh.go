package git

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
)

// FetchPR uses the GitHub CLI to retrieve PR metadata and file list.
func FetchPR(prNumber string) (*PullRequest, error) {
	// Fetch PR metadata via GraphQL (exclude files — capped at 100 by GraphQL)
	fields := "number,title,body,state,baseRefName,headRefName,headRefOid,author,headRepository,reviewDecision"

	cmd := exec.Command("gh", "pr", "view", prNumber, "--json", fields)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gh pr view failed: %v\n%s", err, stderr.String())
	}

	var pr PullRequest
	if err := json.Unmarshal(stdout.Bytes(), &pr); err != nil {
		return nil, fmt.Errorf("failed to parse gh output: %v", err)
	}

	// Fetch all changed files via REST API (supports pagination beyond 100)
	files, err := fetchPRFiles(pr.Number)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch PR files: %w", err)
	}
	pr.Files = files

	// Fallback: if headRepository is empty, resolve from current repo
	if pr.HeadRepository.Owner.Login == "" || pr.HeadRepository.Name == "" {
		if owner, name, err := currentRepo(); err == nil {
			pr.HeadRepository.Owner.Login = owner
			pr.HeadRepository.Name = name
		}
	}

	return &pr, nil
}

// RepoRoot returns the absolute path to the root of the current git repository.
func RepoRoot() (string, error) {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %w", err)
	}
	return string(bytes.TrimSpace(stdout.Bytes())), nil
}

// GitDir returns the absolute path to the git directory of the
// repository containing dir (the current directory when dir is "").
// Use it instead of joining ".git" onto the repo root: in a linked
// worktree (`git worktree add`) .git is a file pointing at
// <main>/.git/worktrees/<name>, so "<root>/.git/..." is not a usable
// directory there.
func GitDir(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--absolute-git-dir")
	cmd.Dir = dir
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git rev-parse --absolute-git-dir: %w", err)
	}
	return string(bytes.TrimSpace(stdout.Bytes())), nil
}

// currentRepo returns the owner and name of the current GitHub repository
// by querying the gh CLI.
func currentRepo() (owner, name string, err error) {
	cmd := exec.Command("gh", "repo", "view", "--json", "owner,name")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", "", err
	}
	var repo struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &repo); err != nil {
		return "", "", err
	}
	return repo.Owner.Login, repo.Name, nil
}

// prFileREST matches the GitHub REST API response for PR file entries.
type prFileREST struct {
	Filename  string `json:"filename"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	// PreviousFilename is set for renamed files.
	PreviousFilename string `json:"previous_filename"`
}

// fetchPRFiles retrieves all changed files for a PR using the REST API
// with automatic pagination (no 100-file cap).
// Uses {owner}/{repo} template variables resolved by gh to the current repo.
func fetchPRFiles(prNumber int) ([]PRFile, error) {
	endpoint := fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/files?per_page=100", prNumber)
	cmd := exec.Command("gh", "api", endpoint, "--paginate")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gh api failed: %v\n%s", err, stderr.String())
	}

	// --paginate emits one JSON array per page, concatenated.
	apiFiles, err := decodePaginatedArrays[prFileREST](stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("failed to parse file list: %v", err)
	}

	files := make([]PRFile, len(apiFiles))
	for i, f := range apiFiles {
		files[i] = PRFile{
			Path:         f.Filename,
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			PreviousPath: f.PreviousFilename,
		}
	}

	return files, nil
}
