package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"refs/heads/main", "refs/heads/main", true},
		{"refs/heads/main", "refs/heads/dev", false},
		{"refs/tags/v*", "refs/tags/v1.2.3", true},
		{"refs/tags/v*", "refs/tags/v1/rc", false}, // * 不跨 /
		{"refs/tags/v**", "refs/tags/v1/rc", true}, // ** 跨 /
		{"*/*/main", "refs/heads/main", true},
		{"zunley/oidc-deploy/.github/workflows/deploy.yml@refs/heads/main",
			"zunley/oidc-deploy/.github/workflows/deploy.yml@refs/heads/main", true},
		{"zunley/oidc-deploy/.github/workflows/deploy.yml@**",
			"zunley/oidc-deploy/.github/workflows/deploy.yml@refs/tags/v1", true},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
	}
	for _, c := range cases {
		if got := GlobMatch(c.pattern, c.s); got != c.want {
			t.Errorf("GlobMatch(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deploy.yml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadSingleAndList(t *testing.T) {
	path := writeConfig(t, `
audience: "x.example.com"
targets:
  acme/app:
    target: /srv/app
  acme/dual:
    - target: /srv/preview
      refs: ["refs/heads/main"]
    - target: /srv/prod
      refs: ["refs/tags/v*"]
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Audience != "x.example.com" {
		t.Errorf("audience = %q", c.Audience)
	}
	if len(c.Targets["acme/app"]) != 1 {
		t.Errorf("单条映射应展开为 1 条规则，got %d", len(c.Targets["acme/app"]))
	}
	// 默认值
	if got := c.Targets["acme/app"][0].Refs; len(got) != 1 || got[0] != "refs/heads/main" {
		t.Errorf("默认 refs = %v", got)
	}

	// 多条规则按 ref 取第一条命中的
	if t2, ok := c.Targets["acme/dual"].MatchRef("refs/tags/v1.0"); !ok || t2.Target != "/srv/prod" {
		t.Errorf("tag 应命中 prod，got %+v ok=%v", t2, ok)
	}
	if t2, ok := c.Targets["acme/dual"].MatchRef("refs/heads/dev"); ok {
		t.Errorf("dev 不应命中，got %+v", t2)
	}
}

func TestLoadRejectsBadConfig(t *testing.T) {
	cases := map[string]string{
		"key 非仓库名": `
targets:
  not-a-repo:
    target: /srv/x
`,
		"相对路径": `
targets:
  acme/app:
    target: srv/x
`,
		"无 targets": `
audience: "x.example.com"
`,
		"未知字段": `
targets:
  acme/app:
    target: /srv/x
    typo_field: 1
`,
	}
	for name, body := range cases {
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Errorf("%s：应报错", name)
		}
	}
}
