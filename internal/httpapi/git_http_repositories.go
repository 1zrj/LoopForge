package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"

	"github.com/gin-gonic/gin"
)

// gitHTTPRepositoriesClient lists repositories on user-configured hosts; tests
// replace it, exactly like gitHTTPVerifyClient for token verification.
var gitHTTPRepositoriesClient = gitegress.Client

// gitHostRepository is the picker's platform-neutral repository description;
// both the wizard and the repository drawer consume this shape.
type gitHostRepository struct {
	FullName      string `json:"full_name"`
	HTMLURL       string `json:"html_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

// gitHTTPCredentialRepositories lists the repositories readable with the
// user's credential for one configured Git host, so the project wizard and the
// repository drawer can offer per-host selection instead of a GitHub-only
// picker. Hosts the platform cannot list answer HTTP 400 with a reason the
// frontend shows above the manual address input.
func (h *usersHandlers) gitHTTPCredentialRepositories(c *gin.Context) {
	id, ok := h.gitHTTPCredentialOwner(c)
	if !ok {
		return
	}
	cred, ok := h.repo.GitHTTPCredentialByID(c.Request.Context(), id, c.Param("credID"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "此主机的访问令牌已不存在"})
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 10000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效页码"})
		return
	}
	if strings.HasPrefix(cred.Host, "http://") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "HTTP 主机不支持列出仓库，请手动填写地址"})
		return
	}
	listURL, unsupported := gitHostRepositoriesURL(cred.GitHTTPCredential, page)
	if unsupported != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": unsupported})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	repositories, hasMore, err := fetchGitHostRepositories(ctx, cred, listURL, gitHTTPRepositoriesClient(h.repo.PlatformGitHTTPSAddresses))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": gitHostRepositoriesError(cred, err)})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"repositories": repositories, "hasMore": hasMore, "page": page})
}

// gitHostRepositoriesURL builds the listing request for the credential's
// platform, or returns the reason the platform cannot list repositories.
func gitHostRepositoriesURL(cred domain.GitHTTPCredential, page int) (string, string) {
	base := cred.APIBase()
	if base == "" {
		return "", "该平台暂不支持列出仓库，请手动填写地址"
	}
	switch cred.Platform {
	case domain.GitPlatformGitHub:
		// Same filter set as githubHandlers.repositories so both entry points
		// offer the same repositories for github.com.
		return strings.TrimRight(base, "/") + "/user/repos?per_page=100&sort=updated&affiliation=owner,collaborator,organization_member&page=" + strconv.Itoa(page), ""
	case domain.GitPlatformGitLab:
		return strings.TrimRight(base, "/") + "/projects?membership=true&order_by=last_activity_at&sort=desc&per_page=100&page=" + strconv.Itoa(page), ""
	default:
		return "", "该平台暂不支持列出仓库，请手动填写地址"
	}
}

// fetchGitHostRepositories normalizes the platform responses into
// gitHostRepository. hasMore follows each platform's page size.
func fetchGitHostRepositories(ctx context.Context, cred domain.GitHTTPCredentialSecret, listURL string, client *http.Client) ([]gitHostRepository, bool, error) {
	if client == nil || cred.Token == "" {
		return nil, false, errInvalidGitHostRequest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return nil, false, errInvalidGitHostRequest
	}
	name, value := cred.APIAuthHeader()
	req.Header.Set(name, value)
	if cred.Platform == domain.GitPlatformGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, false, gitHTTPAPIStatusError{status: res.StatusCode}
	}
	body := io.LimitReader(res.Body, 4<<20)
	switch cred.Platform {
	case domain.GitPlatformGitLab:
		var projects []struct {
			PathWithNamespace string `json:"path_with_namespace"`
			WebURL            string `json:"web_url"`
			DefaultBranch     string `json:"default_branch"`
			Visibility        string `json:"visibility"`
		}
		if json.NewDecoder(body).Decode(&projects) != nil {
			return nil, false, errInvalidGitHostResponse
		}
		out := make([]gitHostRepository, 0, len(projects))
		for _, project := range projects {
			if project.PathWithNamespace == "" || project.WebURL == "" {
				continue
			}
			out = append(out, gitHostRepository{
				FullName:      project.PathWithNamespace,
				HTMLURL:       project.WebURL,
				DefaultBranch: project.DefaultBranch,
				Private:       strings.EqualFold(project.Visibility, "private"),
			})
		}
		return out, len(projects) == 100, nil
	default:
		var repositories []struct {
			FullName      string `json:"full_name"`
			HTMLURL       string `json:"html_url"`
			DefaultBranch string `json:"default_branch"`
			Private       bool   `json:"private"`
		}
		if json.NewDecoder(body).Decode(&repositories) != nil {
			return nil, false, errInvalidGitHostResponse
		}
		out := make([]gitHostRepository, 0, len(repositories))
		for _, repository := range repositories {
			if repository.FullName == "" || repository.HTMLURL == "" {
				continue
			}
			out = append(out, gitHostRepository{
				FullName:      repository.FullName,
				HTMLURL:       repository.HTMLURL,
				DefaultBranch: repository.DefaultBranch,
				Private:       repository.Private,
			})
		}
		return out, len(repositories) == 100, nil
	}
}

// gitHostRepositoriesError keeps the picker's host-trust and status messages
// aligned with token verification.
func gitHostRepositoriesError(cred domain.GitHTTPCredentialSecret, err error) string {
	var statusErr gitHTTPAPIStatusError
	switch {
	case errors.Is(err, gitegress.ErrNonPublicAddress):
		return "此 Git HTTPS 主机尚未授权，请联系平台管理员在「Git 主机信任」中登记。"
	case errors.Is(err, gitegress.ErrHTTPSAddressChanged):
		return "Git 主机解析地址已变更，请联系平台管理员更新该主机的 HTTPS 授权。"
	case errors.Is(err, gitegress.ErrHTTPSHostLookup):
		return "暂时无法读取 Git 主机授权，请稍后重试。"
	case errors.As(err, &statusErr):
		return fmt.Sprintf("%s 返回 HTTP %d，请检查令牌", cred.Host, statusErr.status)
	case errors.Is(err, errInvalidGitHostResponse):
		return fmt.Sprintf("%s 返回了无法识别的响应", cred.Host)
	case errors.Is(err, errInvalidGitHostRequest):
		return "无效的仓库列表请求"
	default:
		return fmt.Sprintf("无法连接 %s：%v", cred.Host, err)
	}
}
