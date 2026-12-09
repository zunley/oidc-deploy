// Package config 定义 deploy.yml 的 schema、加载校验与落点路由。
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Target 一个部署落点：放到哪、允许什么 ref/workflow/event、落盘后执行什么钩子。
type Target struct {
	Target   string   `yaml:"target"`    // 必填，制品解压后的落盘目录（整体替换）
	Refs     []string `yaml:"refs"`      // ref 白名单 glob，默认 ["refs/heads/main"]
	Workflow string   `yaml:"workflow"`  // job_workflow_ref 白名单 glob，可选
	Events   []string `yaml:"events"`    // event_name 白名单，默认 push/workflow_dispatch/release
	Hook     string   `yaml:"hook"`      // 落盘后执行的 shell 命令（cwd=落点目录），可选
	MaxBytes int64    `yaml:"max_bytes"` // 本落点上传上限，0 = 用全局 max_bytes
}

// TargetList 同一仓库的落点规则：单条写成映射，多条写成列表（按顺序取第一条 ref 命中的）。
type TargetList []Target

func (l *TargetList) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		var t Target
		if err := decodeStrict(node, &t); err != nil {
			return err
		}
		*l = TargetList{t}
		return nil
	}
	var list []Target
	if err := decodeStrict(node, &list); err != nil {
		return err
	}
	*l = TargetList(list)
	return nil
}

// decodeStrict 带 KnownFields 的节点解码（node.Decode 会丢失外层的严格模式）。
func decodeStrict(node *yaml.Node, v any) error {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	if err := enc.Encode(node); err != nil {
		return err
	}
	_ = enc.Close()
	dec := yaml.NewDecoder(&buf)
	dec.KnownFields(true)
	return dec.Decode(v)
}

// MatchRef 返回第一条 ref 命中的落点规则。
func (l TargetList) MatchRef(ref string) (Target, bool) {
	for _, t := range l {
		if MatchAny(t.Refs, ref) {
			return t, true
		}
	}
	return Target{}, false
}

// Config 服务全局配置（deploy.yml）。
type Config struct {
	Listen   string                `yaml:"listen"`    // 默认 0.0.0.0:9105
	Issuer   string                `yaml:"issuer"`    // 默认 GitHub Actions OIDC issuer
	JWKSURL  string                `yaml:"jwks_url"`  // 默认 issuer + /.well-known/jwks
	Audience string                `yaml:"audience"`  // token 的 aud 必须等于它（= action 的 server 主机名）
	MaxBytes int64                 `yaml:"max_bytes"` // 全局上传上限，默认 256 MiB
	Targets  map[string]TargetList `yaml:"targets"`   // key = GitHub 仓库 owner/name，路由键 = token 的 repository claim
}

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Load 读取并校验配置；字符串字段支持 ${ENV} 展开。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // 字段写错直接报错，不静默忽略
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	if c.Listen == "" {
		c.Listen = "0.0.0.0:9105"
	}
	if c.Issuer == "" {
		c.Issuer = "https://token.actions.githubusercontent.com"
	}
	if c.Audience == "" {
		c.Audience = "oidc.merore.com"
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = 256 << 20
	}
	if len(c.Targets) == 0 {
		return nil, errors.New("config: targets 不能为空")
	}

	for repo, rules := range c.Targets {
		if !repoPattern.MatchString(repo) {
			return nil, fmt.Errorf("config: targets 的 key %q 不是 owner/name 形式的仓库名", repo)
		}
		if len(rules) == 0 {
			return nil, fmt.Errorf("config: 仓库 %q 没有任何落点规则", repo)
		}
		for i, t := range rules {
			t.Target = expandEnv(t.Target)
			t.Hook = expandEnv(t.Hook)
			if !filepath.IsAbs(t.Target) {
				return nil, fmt.Errorf("config: 仓库 %q 第 %d 条规则的 target 必须是绝对路径", repo, i+1)
			}
			if len(t.Refs) == 0 {
				t.Refs = []string{"refs/heads/main"}
			}
			if len(t.Events) == 0 {
				t.Events = []string{"push", "workflow_dispatch", "release"}
			}
			rules[i] = t
		}
	}
	return &c, nil
}

func expandEnv(s string) string {
	return os.Expand(s, os.Getenv)
}

// GlobMatch 极简 glob：`*` 匹配非 / 字符，`**` 匹配任意字符，`?` 匹配单个非 / 字符。
func GlobMatch(pattern, s string) bool {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString(`[^/]*`)
			}
		case '?':
			b.WriteString(`[^/]`)
		default:
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return false
	}
	return re.MatchString(s)
}

// MatchAny 任一 pattern 命中即 true。
func MatchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if GlobMatch(p, s) {
			return true
		}
	}
	return false
}
