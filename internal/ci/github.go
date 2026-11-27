// Package ci runs GitHub Actions jobs on Ship sandboxes ("Ship CI"): it receives
// workflow_job webhooks, creates a sandbox per job, starts a just-in-time self-hosted runner
// in it, tracks the job, and deletes the sandbox when the job ends.
package ci

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHub is a small REST client for what CI needs. With AppID and PrivateKey set it
// authenticates as a GitHub App; otherwise it uses per-installation PATs.
type GitHub struct {
	APIURL     string // https://api.github.com
	WebURL     string // https://github.com
	AppID      int64
	AppSlug    string // for the install URL
	PrivateKey *rsa.PrivateKey
	HTTP       *http.Client
	Now        func() time.Time

	mu     sync.Mutex
	tokens map[int64]cachedToken
}

type cachedToken struct {
	token string
	exp   time.Time
}

// NewGitHub returns a client for api.github.com.
func NewGitHub() *GitHub {
	return &GitHub{APIURL: "https://api.github.com", WebURL: "https://github.com", HTTP: &http.Client{Timeout: 30 * time.Second},
		Now: time.Now, tokens: map[int64]cachedToken{}}
}

// ParsePrivateKey reads a GitHub App private key (PKCS#1 or PKCS#8 PEM).
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode(pemBytes)
	if b == nil {
		return nil, errors.New("ci: no PEM block in private key")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("ci: private key is not RSA")
	}
	return rk, nil
}

// GitHubError is a non-2xx answer.
type GitHubError struct {
	Status  int
	Message string
}

func (e *GitHubError) Error() string { return fmt.Sprintf("github: %d %s", e.Status, e.Message) }

// AppJWT signs a 9-minute RS256 JWT for the App.
func (g *GitHub) AppJWT() (string, error) {
	if g.PrivateKey == nil || g.AppID == 0 {
		return "", errors.New("ci: GitHub App not configured")
	}
	now := g.Now()
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": strconv.FormatInt(g.AppID, 10)})
	msg := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(nil, g.PrivateKey, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return msg + "." + enc.EncodeToString(sig), nil
}

func (g *GitHub) do(ctx context.Context, method, path, auth string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	url := path
	if !strings.HasPrefix(path, "http") {
		url = strings.TrimRight(g.APIURL, "/") + path
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return &GitHubError{Status: resp.StatusCode, Message: firstNonEmpty(e.Message, http.StatusText(resp.StatusCode))}
	}
	switch o := out.(type) {
	case nil:
	case *[]byte:
		*o = b
	default:
		return json.Unmarshal(b, out)
	}
	return nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// InstallationToken returns a cached installation access token.
func (g *GitHub) InstallationToken(ctx context.Context, installationID int64) (string, error) {
	g.mu.Lock()
	if g.tokens == nil {
		g.tokens = map[int64]cachedToken{}
	}
	if t, ok := g.tokens[installationID]; ok && g.Now().Before(t.exp.Add(-2*time.Minute)) {
		g.mu.Unlock()
		return t.token, nil
	}
	g.mu.Unlock()
	jwt, err := g.AppJWT()
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := g.do(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", installationID), "Bearer "+jwt, nil, &out); err != nil {
		return "", err
	}
	g.mu.Lock()
	g.tokens[installationID] = cachedToken{out.Token, out.ExpiresAt}
	g.mu.Unlock()
	return out.Token, nil
}

// AppInstallation describes an installation (App JWT auth).
type AppInstallation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	HTMLURL string `json:"html_url"`
}

func (g *GitHub) GetInstallation(ctx context.Context, id int64) (*AppInstallation, error) {
	jwt, err := g.AppJWT()
	if err != nil {
		return nil, err
	}
	var out AppInstallation
	return &out, g.do(ctx, "GET", fmt.Sprintf("/app/installations/%d", id), "Bearer "+jwt, nil, &out)
}

// Repo is the part of a repository CI needs.
type Repo struct {
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
	HTMLURL  string `json:"html_url"`
}

// InstallationRepos lists the repositories an installation token can see.
func (g *GitHub) InstallationRepos(ctx context.Context, token string) ([]Repo, error) {
	var all []Repo
	for page := 1; page <= 10; page++ {
		var out struct {
			Repositories []Repo `json:"repositories"`
		}
		if err := g.do(ctx, "GET", fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), "token "+token, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Repositories...)
		if len(out.Repositories) < 100 {
			break
		}
	}
	return all, nil
}

// GetRepo reads one repository (PAT connect).
func (g *GitHub) GetRepo(ctx context.Context, token, fullName string) (*Repo, error) {
	var out Repo
	return &out, g.do(ctx, "GET", "/repos/"+fullName, "token "+token, nil, &out)
}

// CreateRepoWebhook subscribes a repository to workflow_job events (PAT connect).
func (g *GitHub) CreateRepoWebhook(ctx context.Context, token, fullName, url, secret string) error {
	return g.do(ctx, "POST", "/repos/"+fullName+"/hooks", "token "+token, map[string]any{
		"name": "web", "active": true, "events": []string{"workflow_job"},
		"config": map[string]any{"url": url, "content_type": "json", "secret": secret, "insecure_ssl": "0"},
	}, nil)
}

// JITConfig asks for a just-in-time runner config that runs one job and removes itself.
func (g *GitHub) JITConfig(ctx context.Context, token, fullName, runnerName string, labels []string, runnerGroupID int64) (string, error) {
	if runnerGroupID == 0 {
		runnerGroupID = 1
	}
	var out struct {
		EncodedJITConfig string `json:"encoded_jit_config"`
	}
	err := g.do(ctx, "POST", "/repos/"+fullName+"/actions/runners/generate-jitconfig", "token "+token, map[string]any{
		"name": runnerName, "runner_group_id": runnerGroupID, "labels": labels, "work_folder": "_work",
	}, &out)
	return out.EncodedJITConfig, err
}

// JobLogs downloads the plain-text log of a job (GitHub answers with a redirect).
func (g *GitHub) JobLogs(ctx context.Context, token, fullName string, jobID int64) (string, error) {
	var b []byte
	err := g.do(ctx, "GET", fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", fullName, jobID), "token "+token, nil, &b)
	return string(b), err
}

// User looks up a GitHub user (public repo allow-list).
type User struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

func (g *GitHub) GetUser(ctx context.Context, token, login string) (*User, error) {
	auth := ""
	if token != "" {
		auth = "token " + token
	}
	var out User
	return &out, g.do(ctx, "GET", "/users/"+login, auth, nil, &out)
}

// InstallURL is where a user installs the App; GitHub returns to the App's setup URL with
// installation_id and state.
func (g *GitHub) InstallURL(state string) string {
	return fmt.Sprintf("%s/apps/%s/installations/new?state=%s", strings.TrimRight(g.WebURL, "/"), g.AppSlug, state)
}
