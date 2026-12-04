package git

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
)

// PRGateState is the subset of PR state `prr review --ci` decides on.
type PRGateState struct {
	IsDraft           bool   `json:"isDraft"`
	HeadRefOid        string `json:"headRefOid"`
	IsCrossRepository bool   `json:"isCrossRepository"` // head branch lives in a fork
	Labels            []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// HasLabel reports whether the PR carries the named label.
func (s PRGateState) HasLabel(name string) bool {
	for _, l := range s.Labels {
		if l.Name == name {
			return true
		}
	}
	return false
}

// PRReview is one submitted review on a PR, as returned by the REST API.
type PRReview struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		Login string `json:"login"` // REST form: bots carry the "[bot]" suffix
	} `json:"user"`
	CommitID string `json:"commit_id"`
}

// FetchPRGateState returns draft/fork/head/label state for a PR.
func FetchPRGateState(prNumber string) (PRGateState, error) {
	out, err := ghOutput("pr", "view", prNumber, "--json", "isDraft,headRefOid,isCrossRepository,labels")
	if err != nil {
		return PRGateState{}, err
	}
	return parsePRGateState(out)
}

func parsePRGateState(data []byte) (PRGateState, error) {
	var s PRGateState
	if err := json.Unmarshal(data, &s); err != nil {
		return PRGateState{}, fmt.Errorf("failed to parse PR state: %v", err)
	}
	if s.HeadRefOid == "" {
		return PRGateState{}, fmt.Errorf("PR state has no headRefOid")
	}
	return s, nil
}

// FetchPRReviews returns every submitted review on a PR. The REST API is
// used rather than `gh pr view --json reviews` because it reports bot
// authors by their full login (e.g. "github-actions[bot]"), which is what
// the CI gate matches on.
func FetchPRReviews(prNumber string) ([]PRReview, error) {
	out, err := ghOutput("api",
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%s/reviews?per_page=100", prNumber),
		"--paginate",
	)
	if err != nil {
		return nil, err
	}
	// --paginate emits one JSON array per page, concatenated.
	reviews, err := decodePaginatedArrays[PRReview](out)
	if err != nil {
		return nil, fmt.Errorf("failed to parse PR reviews: %v", err)
	}
	return reviews, nil
}

// RemovePRLabel removes a label from a PR (PRs are issues for labels).
func RemovePRLabel(prNumber, label string) error {
	_, err := ghOutput("api", "--method", "DELETE",
		fmt.Sprintf("repos/{owner}/{repo}/issues/%s/labels/%s", prNumber, url.PathEscape(label)))
	return err
}

// LocalHead returns the commit checked out in the current directory.
func LocalHead() (string, error) {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %v\n%s", err, stderr.String())
	}
	return string(bytes.TrimSpace(stdout.Bytes())), nil
}

func ghOutput(args ...string) ([]byte, error) {
	cmd := exec.Command("gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gh %s failed: %v\n%s", args[0], err, stderr.String())
	}
	return stdout.Bytes(), nil
}
