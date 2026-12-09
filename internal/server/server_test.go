package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/zunley/oidc-deploy/internal/auth"
	"github.com/zunley/oidc-deploy/internal/config"
)

// stubVerifier 测试桩：按预设返回 claims 或错误。
type stubVerifier struct {
	claims *auth.Claims
	err    error
}

func (s stubVerifier) Verify(ctx context.Context, raw string) (*auth.Claims, error) {
	return s.claims, s.err
}

func testServer(t *testing.T, cfgYAML string, ver TokenVerifier) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "deploy.yml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, ver), cfg.Targets["acme/app"][0].Target
}

func okClaims() *auth.Claims {
	return &auth.Claims{
		Repository:     "acme/app",
		Ref:            "refs/heads/main",
		EventType:      "push",
		JobWorkflowRef: "acme/app/.github/workflows/deploy.yml@refs/heads/main",
		RunID:          "42",
		RunAttempt:     "1",
		SHA:            "abc",
	}
}

func deployCfg(target string) string {
	return `
audience: "x.example.com"
targets:
  acme/app:
    target: ` + target + `
    refs: ["refs/heads/main"]
    events: ["push"]
`
}

func post(s *Server, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/deploy", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec
}

func tarGz(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "hello"
	if err := tw.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestDeployRejectsBadRequests(t *testing.T) {
	s, _ := testServer(t, deployCfg(filepath.Join(t.TempDir(), "site")), stubVerifier{claims: okClaims()})

	// 方法不对
	req := httptest.NewRequest(http.MethodGet, "/deploy", nil)
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /deploy = %d", rec.Code)
	}

	// 无 token
	req = httptest.NewRequest(http.MethodPost, "/deploy", nil)
	rec = httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("无 token = %d", rec.Code)
	}

	// 验票失败
	s2, _ := testServer(t, deployCfg(filepath.Join(t.TempDir(), "site")), stubVerifier{err: errors.New("bad")})
	if rec := post(s2, tarGz(t)); rec.Code != http.StatusUnauthorized {
		t.Errorf("验票失败 = %d", rec.Code)
	}
}

func TestDeployPolicy(t *testing.T) {
	target := filepath.Join(t.TempDir(), "site")
	cfg := deployCfg(target)

	// 仓库未配置 → 404
	s, _ := testServer(t, cfg, stubVerifier{claims: &auth.Claims{Repository: "acme/other", Ref: "refs/heads/main", EventType: "push"}})
	if rec := post(s, tarGz(t)); rec.Code != http.StatusNotFound {
		t.Errorf("未知仓库 = %d", rec.Code)
	}

	// ref 不在白名单 → 403
	c := okClaims()
	c.Ref = "refs/heads/dev"
	s2, _ := testServer(t, cfg, stubVerifier{claims: c})
	if rec := post(s2, tarGz(t)); rec.Code != http.StatusForbidden {
		t.Errorf("ref 越权 = %d", rec.Code)
	}

	// event 不在白名单 → 403
	c = okClaims()
	c.EventType = "pull_request_target"
	s3, _ := testServer(t, cfg, stubVerifier{claims: c})
	if rec := post(s3, tarGz(t)); rec.Code != http.StatusForbidden {
		t.Errorf("event 越权 = %d", rec.Code)
	}
}

func TestDeployHappyPathAndReplay(t *testing.T) {
	target := filepath.Join(t.TempDir(), "site")
	s, _ := testServer(t, deployCfg(target), stubVerifier{claims: okClaims()})

	if rec := post(s, tarGz(t)); rec.Code != http.StatusOK {
		t.Fatalf("部署 = %d, body=%s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(target, "index.html"))
	if err != nil || string(got) != "hello" {
		t.Errorf("落盘内容 = %q, %v", got, err)
	}

	// 同一 run 的 token 重放 → 409
	if rec := post(s, tarGz(t)); rec.Code != http.StatusConflict {
		t.Errorf("重放 = %d", rec.Code)
	}
}
