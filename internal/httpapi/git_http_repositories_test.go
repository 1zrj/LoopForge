package httpapi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/gitegress"
)

// gitRepoListFixture routes every request to one test server, keyed by Host,
// mirroring TestVerifyGitHTTPCredential's transport swap.
func gitRepoListFixture(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(handle))
	t.Cleanup(srv.Close)
	previous := gitHTTPRepositoriesClient
	gitHTTPRepositoriesClient = func(gitegress.HTTPSHostLookup) *http.Client {
		transport := srv.Client().Transport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: transport.TLSClientConfig.RootCAs, ServerName: "example.com"}
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
		return &http.Client{Transport: transport}
	}
	t.Cleanup(func() { gitHTTPRepositoriesClient = previous })
}

func TestGitHTTPCredentialRepositories(t *testing.T) {
	gitRepoListFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "api.github.com" && r.URL.Path == "/user/repos":
			if r.Header.Get("Authorization") != "Bearer gh-list-token" || r.Header.Get("Accept") != "application/vnd.github+json" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("affiliation") != "owner,collaborator,organization_member" || r.URL.Query().Get("per_page") != "100" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"full_name":"team/web-console","html_url":"https://github.com/team/web-console","default_branch":"develop","private":true}]`))
		case r.Host == "gitlab.example.org" && r.URL.Path == "/api/v4/projects":
			if r.Header.Get("PRIVATE-TOKEN") != "glpat-list-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("membership") != "true" || r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("page") != "1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"path_with_namespace":"team/service","web_url":"https://gitlab.example.org/team/service","default_branch":"main","visibility":"private"},{"path_with_namespace":"","web_url":"https://gitlab.example.org/skip"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	f := cvBNewHTTPFixture(t)
	endpoint := fmt.Sprintf("/api/users/%d/git-http-credentials", f.user.ID)
	save := func(input map[string]any) string {
		t.Helper()
		resp := cvBRequest(t, f, http.MethodPut, endpoint, input, true)
		if resp.Code != http.StatusOK {
			t.Fatalf("save credential %v: HTTP %d %s", input, resp.Code, resp.Body.String())
		}
		var decoded []struct {
			ID   string `json:"id"`
			Host string `json:"host"`
		}
		if json.Unmarshal(resp.Body.Bytes(), &decoded) != nil {
			t.Fatalf("save credential %v: %s", input, resp.Body.String())
		}
		for _, credential := range decoded {
			if credential.Host == input["host"] {
				return credential.ID
			}
		}
		t.Fatalf("save credential %v: %s", input, resp.Body.String())
		return ""
	}
	githubID := save(map[string]any{"host": "github.com", "name": "GitHub", "token": "gh-list-token"})
	gitlabID := save(map[string]any{"host": "gitlab.example.org", "name": "Corp GitLab", "platform": "gitlab", "token": "glpat-list-token"})
	otherID := save(map[string]any{"host": "git.example.org", "name": "Plain host", "platform": "other", "token": "opaque-token"})

	list := func(credID, page string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		path := endpoint + "/" + credID + "/repositories"
		if page != "" {
			path += "?page=" + page
		}
		resp := cvBRequest(t, f, http.MethodGet, path, nil, true)
		var body map[string]any
		if json.Unmarshal(resp.Body.Bytes(), &body) != nil {
			t.Fatalf("list %s: HTTP %d %s", path, resp.Code, resp.Body.String())
		}
		return resp, body
	}

	if resp, _ := list("999", ""); resp.Code != http.StatusNotFound {
		t.Fatalf("unknown credential returned HTTP %d", resp.Code)
	}
	if resp, _ := list(githubID, "bad"); resp.Code != http.StatusBadRequest {
		t.Fatalf("invalid page returned HTTP %d", resp.Code)
	}
	if resp := cvBRequest(t, f, http.MethodGet, fmt.Sprintf("/api/users/%d/git-http-credentials/%s/repositories", f.user.ID+1, githubID), nil, true); resp.Code != http.StatusForbidden {
		t.Fatalf("another account's repositories returned HTTP %d", resp.Code)
	}

	resp, body := list(githubID, "2")
	if resp.Code != http.StatusOK {
		t.Fatalf("github repositories: HTTP %d %s", resp.Code, resp.Body.String())
	}
	if repositories := body["repositories"].([]any); len(repositories) != 1 || repositories[0].(map[string]any)["full_name"] != "team/web-console" || repositories[0].(map[string]any)["default_branch"] != "develop" {
		t.Fatalf("github repositories = %v", repositories)
	}
	if body["hasMore"] != false || body["page"] != float64(2) {
		t.Fatalf("github paging = %v", body)
	}
	if strings.Contains(resp.Body.String(), "gh-list-token") {
		t.Fatal("repository listing must not echo the token")
	}

	_, body = list(gitlabID, "")
	if repositories := body["repositories"].([]any); len(repositories) != 1 {
		t.Fatalf("gitlab projects = %v; incomplete entries must be skipped", body["repositories"])
	} else {
		project := repositories[0].(map[string]any)
		if project["full_name"] != "team/service" || project["html_url"] != "https://gitlab.example.org/team/service" || project["private"] != true {
			t.Fatalf("gitlab project = %v", project)
		}
	}

	resp, body = list(otherID, "")
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("unlistable platform returned HTTP %d", resp.Code)
	}
	if message, _ := body["error"].(string); !strings.Contains(message, "手动填写") {
		t.Fatalf("unlistable platform error = %v; must state the manual fallback", body["error"])
	}
}

func TestGitHTTPCredentialRepositoriesHostErrors(t *testing.T) {
	gitRepoListFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	f := cvBNewHTTPFixture(t)
	endpoint := fmt.Sprintf("/api/users/%d/git-http-credentials", f.user.ID)
	resp := cvBRequest(t, f, http.MethodPut, endpoint, map[string]any{"host": "github.com", "name": "GitHub", "token": "expired-token"}, true)
	var creds []struct {
		ID string `json:"id"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &creds) != nil {
		t.Fatalf("save credential: HTTP %d %s", resp.Code, resp.Body.String())
	}
	resp = cvBRequest(t, f, http.MethodGet, endpoint+"/"+creds[0].ID+"/repositories?page=1", nil, true)
	if resp.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure returned HTTP %d", resp.Code)
	}
	if message := resp.Body.String(); !strings.Contains(message, strconv.Itoa(http.StatusUnauthorized)) || strings.Contains(message, "expired-token") {
		t.Fatalf("upstream failure message = %s; must name the status without echoing the token", message)
	}
}
