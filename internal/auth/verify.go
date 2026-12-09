// Package auth 负责认证：GitHub OIDC JWT 验票 + 重放防护。
package auth

import (
	"context"
	"encoding/json"
	"strings"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
)

// Claims GitHub Actions OIDC token 里用到的声明。
// 数值型声明（run_id 等）用 flexString 兼容字符串/数字两种形态。
type Claims struct {
	Repository     flexString `json:"repository"`
	Ref            flexString `json:"ref"`
	RefType        flexString `json:"ref_type"`
	EventType      flexString `json:"event_name"`
	JobWorkflowRef flexString `json:"job_workflow_ref"`
	WorkflowRef    flexString `json:"workflow_ref"`
	RunID          flexString `json:"run_id"`
	RunAttempt     flexString `json:"run_attempt"`
	SHA            flexString `json:"sha"`
	Actor          flexString `json:"actor"`
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = ""
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(strings.TrimSpace(string(b)))
	return nil
}

// Verifier 封装 go-oidc：验签 + iss/aud/exp。
type Verifier struct {
	v *gooidc.IDTokenVerifier
}

// NewVerifier 构造验证器。JWKS 拉取是惰性的：首次验签时才出网，
// 之后缓存公钥，遇到未知 kid（GitHub 轮换）自动重拉。jwksURL 留空则由 issuer 推导。
func NewVerifier(ctx context.Context, issuer, jwksURL, audience string) *Verifier {
	if jwksURL == "" {
		jwksURL = strings.TrimSuffix(issuer, "/") + "/.well-known/jwks"
	}
	keySet := gooidc.NewRemoteKeySet(ctx, jwksURL)
	return &Verifier{
		v: gooidc.NewVerifier(issuer, keySet, &gooidc.Config{ClientID: audience}),
	}
}

// Verify 验证原始 JWT，成功则返回 claims。
func (v *Verifier) Verify(ctx context.Context, raw string) (*Claims, error) {
	idToken, err := v.v.Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	var c Claims
	if err := idToken.Claims(&c); err != nil {
		return nil, err
	}
	return &c, nil
}
