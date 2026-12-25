package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type zhipuQuotaMockUpstream struct {
	lastReq *http.Request
	status  int
	body    string
}

func (u *zhipuQuotaMockUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.lastReq = req.Clone(req.Context())
	status := u.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *zhipuQuotaMockUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

type zhipuQuotaMockRepo struct {
	AccountRepository
	account *Account
	updates map[string]any
}

func (r *zhipuQuotaMockRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	return r.account, nil
}

func (r *zhipuQuotaMockRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.updates = updates
	return nil
}

func TestNormalizeZhipuTeamIDs(t *testing.T) {
	t.Parallel()

	require.Equal(t, "", normalizeZhipuOrganizationID(""))
	require.Equal(t, "", normalizeZhipuOrganizationID("   "))
	require.Equal(t, "", normalizeZhipuOrganizationID("org-"))
	require.Equal(t, "org-d37345584F5D4c939457b9780278a7Ca", normalizeZhipuOrganizationID("d37345584F5D4c939457b9780278a7Ca"))
	require.Equal(t, "org-d37345584F5D4c939457b9780278a7Ca", normalizeZhipuOrganizationID("  org-d37345584F5D4c939457b9780278a7Ca  "))
	require.Equal(t, "org-AbC123", normalizeZhipuOrganizationID("ORG-AbC123"))

	require.Equal(t, "", normalizeZhipuProjectID(""))
	require.Equal(t, "", normalizeZhipuProjectID("proj_"))
	require.Equal(t, "proj_0C793C3718Ba420D812B0882aE03Ce02", normalizeZhipuProjectID("0C793C3718Ba420D812B0882aE03Ce02"))
	require.Equal(t, "proj_0C793C3718Ba420D812B0882aE03Ce02", normalizeZhipuProjectID("proj_0C793C3718Ba420D812B0882aE03Ce02"))
	require.Equal(t, "proj_XyZ789", normalizeZhipuProjectID("PROJ_XyZ789"))
}

func TestCNProviderQuotaService_ZhipuTeamAndPersonalRequests(t *testing.T) {
	t.Parallel()

	teamCreditResp := `{
		"code": 200,
		"msg": "success",
		"success": true,
		"data": {
			"level": "max",
			"limits": [
				{"type": "CREDIT_LIMIT", "unit": 3, "number": 5, "usage": 35000, "currentValue": 350, "remaining": 34650, "percentage": 1, "nextResetTime": 1796746275503},
				{"type": "CREDIT_LIMIT", "unit": 6, "number": 1, "usage": 155000, "currentValue": 29450, "remaining": 125550, "percentage": 19, "nextResetTime": 1796872560999}
			]
		}
	}`
	personalCreditResp := `{
		"code": 200,
		"msg": "success",
		"success": true,
		"data": {
			"level": "lite",
			"limits": [
				{"type": "CREDIT_LIMIT", "unit": 3, "number": 5, "usage": 2000, "currentValue": 0, "remaining": 2000, "percentage": 0},
				{"type": "CREDIT_LIMIT", "unit": 6, "number": 1, "usage": 10000, "currentValue": 400, "remaining": 9600, "percentage": 4, "nextResetTime": 1797177704999}
			]
		}
	}`

	cases := []struct {
		name        string
		creds       map[string]any
		respBody    string
		wantURL     string
		wantOrg     string
		wantProject string
		wantLevel   string
		want5h      float64
		wantWeekly  float64
	}{
		{
			name: "team plan normalizes bare org and project IDs",
			creds: map[string]any{
				"account_mode":       AccountModeCoding,
				"api_key":            "test-zhipu-key",
				"base_url":           "https://open.bigmodel.cn/api/coding/paas/v4",
				"zhipu_organization": "d37345584F5D4c939457b9780278a7Ca",
				"zhipu_project":      "0C793C3718Ba420D812B0882aE03Ce02",
			},
			respBody:    teamCreditResp,
			wantURL:     "https://open.bigmodel.cn/api/monitor/usage/quota/limit?type=2",
			wantOrg:     "org-d37345584F5D4c939457b9780278a7Ca",
			wantProject: "proj_0C793C3718Ba420D812B0882aE03Ce02",
			wantLevel:   "max",
			want5h:      1,
			wantWeekly:  19,
		},
		{
			name: "team plan keeps already-prefixed IDs unchanged",
			creds: map[string]any{
				"account_mode":       AccountModeCoding,
				"api_key":            "test-zhipu-key",
				"base_url":           "https://open.bigmodel.cn/api/coding/paas/v4",
				"zhipu_organization": "org-d37345584F5D4c939457b9780278a7Ca",
				"zhipu_project":      "proj_0C793C3718Ba420D812B0882aE03Ce02",
			},
			respBody:    teamCreditResp,
			wantURL:     "https://open.bigmodel.cn/api/monitor/usage/quota/limit?type=2",
			wantOrg:     "org-d37345584F5D4c939457b9780278a7Ca",
			wantProject: "proj_0C793C3718Ba420D812B0882aE03Ce02",
			wantLevel:   "max",
			want5h:      1,
			wantWeekly:  19,
		},
		{
			name: "team plan without project omits bigmodel-project header",
			creds: map[string]any{
				"account_mode":       AccountModeCoding,
				"api_key":            "test-zhipu-key",
				"base_url":           "https://open.bigmodel.cn/api/coding/paas/v4",
				"zhipu_organization": "d37345584F5D4c939457b9780278a7Ca",
			},
			respBody:    teamCreditResp,
			wantURL:     "https://open.bigmodel.cn/api/monitor/usage/quota/limit?type=2",
			wantOrg:     "org-d37345584F5D4c939457b9780278a7Ca",
			wantProject: "",
			wantLevel:   "max",
			want5h:      1,
			wantWeekly:  19,
		},
		{
			name: "personal coding plan skips type=2 and team headers",
			creds: map[string]any{
				"account_mode": AccountModeCoding,
				"api_key":      "test-zhipu-key",
				"base_url":     "https://open.bigmodel.cn/api/coding/paas/v4",
			},
			respBody:    personalCreditResp,
			wantURL:     "https://open.bigmodel.cn/api/monitor/usage/quota/limit",
			wantOrg:     "",
			wantProject: "",
			wantLevel:   "lite",
			want5h:      0,
			wantWeekly:  4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			account := &Account{
				ID:          157,
				Platform:    PlatformZhipu,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Credentials: tc.creds,
			}
			repo := &zhipuQuotaMockRepo{account: account}
			upstream := &zhipuQuotaMockUpstream{status: http.StatusOK, body: tc.respBody}
			svc := NewCNProviderQuotaService(repo, nil, upstream, nil)

			res, err := svc.QueryUsage(context.Background(), account.ID)
			require.NoError(t, err)
			require.True(t, res.Success)
			require.Equal(t, tc.wantLevel, res.PlanLevel)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, tc.wantURL, upstream.lastReq.URL.String())
			require.Equal(t, "test-zhipu-key", upstream.lastReq.Header.Get("Authorization"))
			require.Equal(t, tc.wantOrg, upstream.lastReq.Header.Get("bigmodel-organization"))
			require.Equal(t, tc.wantProject, upstream.lastReq.Header.Get("bigmodel-project"))

			require.Len(t, res.Tiers, 2)
			require.Equal(t, "5h", res.Tiers[0].Window)
			require.InDelta(t, tc.want5h, res.Tiers[0].UsedPercent, 1e-9)
			require.Equal(t, "weekly", res.Tiers[1].Window)
			require.InDelta(t, tc.wantWeekly, res.Tiers[1].UsedPercent, 1e-9)
		})
	}
}
