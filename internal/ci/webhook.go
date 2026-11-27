package ci

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// VerifySignature checks X-Hub-Signature-256 ("sha256=<hex hmac of the body>").
func VerifySignature(secret string, body []byte, header string) bool {
	if secret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

// Sign makes an X-Hub-Signature-256 value (tests, and replaying deliveries).
func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// WorkflowJobEvent is the part of a workflow_job webhook CI reads.
type WorkflowJobEvent struct {
	Action      string `json:"action"` // queued | waiting | in_progress | completed
	WorkflowJob struct {
		ID           int64      `json:"id"`
		RunID        int64      `json:"run_id"`
		Name         string     `json:"name"`
		WorkflowName string     `json:"workflow_name"`
		HeadBranch   string     `json:"head_branch"`
		HeadSHA      string     `json:"head_sha"`
		HTMLURL      string     `json:"html_url"`
		Labels       []string   `json:"labels"`
		Status       string     `json:"status"`
		Conclusion   string     `json:"conclusion"`
		RunnerName   string     `json:"runner_name"`
		StartedAt    *time.Time `json:"started_at"`
		CompletedAt  *time.Time `json:"completed_at"`
		CreatedAt    *time.Time `json:"created_at"`
	} `json:"workflow_job"`
	Repository struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
		HTMLURL  string `json:"html_url"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

// InstallationEvent covers installation and installation_repositories webhooks.
type InstallationEvent struct {
	Action       string `json:"action"` // created | deleted | suspend | unsuspend | added | removed
	Installation struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
	} `json:"installation"`
}
