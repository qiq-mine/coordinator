package artifact

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
)

var reSHA256 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// Meta 记录锁定的产物元数据；协调端只保存元数据，不下载产物本体。
type Meta struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Source string `json:"source"`
}

// ValidateMeta 校验产物元数据合法性：URL 限 http/https、sha256 为 64 位十六进制、大小 > 0。
func ValidateMeta(m Meta) error {
	if strings.ContainsAny(m.URL, "\r\n\t ") {
		return fmt.Errorf("artifact url contains invalid whitespace")
	}
	u, err := url.Parse(m.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("artifact url must be valid http/https URL, got %q", m.URL)
	}
	if !reSHA256.MatchString(m.SHA256) {
		return fmt.Errorf("artifact sha256 must be 64 hex chars, got %q", m.SHA256)
	}
	if m.Size <= 0 {
		return fmt.Errorf("artifact size must be > 0, got %d", m.Size)
	}
	return nil
}

// StoreAuth 描述协调端读取产物元数据时使用的存储地址与凭据。
// 凭据只能发给 StoreURL 对应的 scheme+主机，不得随任意产物 URL 外发，也不得从 https 降级到 http。
type StoreAuth struct {
	StoreURL   string
	Credential string
}

// Resolve 仅通过 HEAD 请求和旁路 .sha256 文件读取产物元数据，绝不向产物本体发 GET。
func Resolve(ctx context.Context, project inventory.Project, version string, client *http.Client) (Meta, error) {
	return ResolveWithStore(ctx, project, version, client, StoreAuth{})
}

// ResolveWithStore 在 Resolve 基础上，仅当请求的 scheme 与主机都与配置的产物存储一致时附加凭据。
func ResolveWithStore(ctx context.Context, project inventory.Project, version string, client *http.Client, auth StoreAuth) (Meta, error) {
	if project.Build.Where == "target" {
		return Meta{}, fmt.Errorf("project %q builds on target; no remote artifact to resolve", project.Name)
	}
	tmpl := strings.TrimSpace(project.Build.Artifact)
	if tmpl == "" {
		return Meta{}, fmt.Errorf("project %q missing build.artifact template", project.Name)
	}
	if strings.TrimSpace(version) == "" {
		return Meta{}, fmt.Errorf("version is required to resolve artifact")
	}
	artifactURL := strings.ReplaceAll(tmpl, "{{version}}", version)
	if strings.Contains(artifactURL, "{{") {
		return Meta{}, fmt.Errorf("unresolved template placeholder in artifact url %q", artifactURL)
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	client = clientWithoutCrossHostCredentials(client, auth)

	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, artifactURL, nil)
	if err != nil {
		return Meta{}, fmt.Errorf("build HEAD request: %w", err)
	}
	applyStoreAuth(headReq, auth)
	headResp, err := client.Do(headReq)
	if err != nil {
		return Meta{}, fmt.Errorf("HEAD artifact: %w", err)
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode < 200 || headResp.StatusCode >= 300 {
		return Meta{}, fmt.Errorf("HEAD artifact returned HTTP %d", headResp.StatusCode)
	}

	size := headResp.ContentLength
	sha := strings.TrimSpace(headResp.Header.Get("X-Checksum-Sha256"))
	if sha == "" {
		sha, err = fetchSidecarSHA256(ctx, client, artifactURL+".sha256", auth)
		if err != nil {
			return Meta{}, err
		}
	}

	meta := Meta{
		URL:    artifactURL,
		SHA256: strings.ToLower(sha),
		Size:   size,
		Source: project.Build.Where,
	}
	if err := ValidateMeta(meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

func fetchSidecarSHA256(ctx context.Context, client *http.Client, shaURL string, auth StoreAuth) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shaURL, nil)
	if err != nil {
		return "", fmt.Errorf("build sidecar request: %w", err)
	}
	applyStoreAuth(req, auth)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET sidecar sha256: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET sidecar sha256 returned HTTP %d", resp.StatusCode)
	}
	// 限制读取 1KB，防止意外读到大文件
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return "", fmt.Errorf("read sidecar sha256: %w", err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty sidecar sha256 response")
	}
	return fields[0], nil
}

func applyStoreAuth(req *http.Request, auth StoreAuth) {
	cred := strings.TrimSpace(auth.Credential)
	if cred == "" || req == nil || req.URL == nil {
		return
	}
	if !sameStoreEndpoint(auth.StoreURL, req.URL) {
		return
	}
	if strings.HasPrefix(strings.ToLower(cred), "bearer ") || strings.HasPrefix(strings.ToLower(cred), "basic ") {
		req.Header.Set("Authorization", cred)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cred)
}

// clientWithoutCrossHostCredentials 复制 client，并在跨主机或跨 scheme 重定向时去掉 Authorization。
// 即使调用方传入自定义 CheckRedirect，跨主机或 https 降级到 http 也不得转发产物存储凭据。
func clientWithoutCrossHostCredentials(base *http.Client, auth StoreAuth) *http.Client {
	cloned := *base
	orig := cloned.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if orig != nil {
			if err := orig(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if len(via) == 0 {
			return nil
		}
		prev := via[len(via)-1]
		if prev.URL == nil || req.URL == nil || !strings.EqualFold(prev.URL.Host, req.URL.Host) || !strings.EqualFold(prev.URL.Scheme, req.URL.Scheme) || !sameStoreEndpoint(auth.StoreURL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Proxy-Authorization")
		}
		return nil
	}
	return &cloned
}

func sameStoreEndpoint(storeURL string, target *url.URL) bool {
	storeURL = strings.TrimSpace(storeURL)
	if storeURL == "" || target == nil {
		return false
	}
	store, err := url.Parse(storeURL)
	if err != nil || store.Host == "" || store.Scheme == "" || target.Scheme == "" {
		return false
	}
	if !strings.EqualFold(store.Host, target.Host) {
		return false
	}
	// scheme 必须一致；https 配置不得把凭据发到同主机的 http。
	return strings.EqualFold(store.Scheme, target.Scheme)
}
