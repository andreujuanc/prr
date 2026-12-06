package git

import (
	"encoding/json"
	"fmt"
)

// ReviewFindingComment is a single inline comment for a batch review submission.
type ReviewFindingComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
	Side string `json:"side"`
}

// SubmitReviewWithFindings creates a GitHub PR review with inline comments.
// Uses the GitHub REST API: POST repos/{owner}/{repo}/pulls/{pr}/reviews
func SubmitReviewWithFindings(prNumber, commitSHA, body string, comments []ReviewFindingComment) error {
	payload := map[string]any{
		"commit_id": commitSHA,
		"body":      body,
		"event":     "COMMENT",
		"comments":  comments,
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal review payload: %w", err)
	}

	if _, err := runGHWrite(payloadBytes, "api",
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%s/reviews", prNumber),
		"--method", "POST",
		"--input", "-",
	); err != nil {
		return fmt.Errorf("submit review: %w", err)
	}

	return nil
}

// PostPRComment posts a general (non-line-specific) comment on a PR.
func PostPRComment(prNumber, body string) error {
	if _, err := runGHWrite(nil, "pr", "comment", prNumber, "--body", body); err != nil {
		return fmt.Errorf("post PR comment: %w", err)
	}

	return nil
}
