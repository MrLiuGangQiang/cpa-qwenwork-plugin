package cpa

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func resolveOAuthDir() string {
	for _, c := range []string{"../oauth", "../../oauth", "oauth"} {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return "../oauth"
}

func (p *Plugin) panelCredential() (*credential, *credentialFile, error) {
	cfg := p.Config()
	dir := resolveOAuthDir()
	files, _ := filepath.Glob(filepath.Join(dir, "qwenwork-*.json"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc credentialFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if doc.Disabled {
			continue
		}
		cred, err := credentialFromStorage(raw, cfg)
		if err == nil {
			return cred, &doc, nil
		}
	}
	cred, err := credentialFromStorage(nil, cfg)
	if err != nil {
		return nil, nil, err
	}
	return cred, &credentialFile{AuthKind: "local", AuthDir: cfg.AuthDir}, nil
}

func (p *Plugin) handleManagementRegister(raw []byte) (any, error) {
	return pluginapi.ManagementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: "/v0/management/cpa-qwenwork/api/state", Description: "CPA QwenWork account, quota and model state"},
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: "/icon.png", Description: "CPA QwenWork icon"},
		},
	}, nil
}

func (p *Plugin) handleManagementHandle(raw []byte) (any, error) {
	var req pluginapi.ManagementRequest
	_ = json.Unmarshal(raw, &req)
	path := strings.ToLower(req.Path)
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if strings.HasSuffix(path, "/icon.png") {
		h := http.Header{}
		h.Set("Content-Type", "image/png")
		h.Set("Cache-Control", "no-cache")
		return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: iconBytes()}, nil
	}
	if strings.Contains(path, "/api/state") {
		return p.handlePanelState()
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusNotFound, Headers: h, Body: []byte(`{"error":"not found"}`)}, nil
}

type panelState struct {
	Account struct {
		Name string `json:"name"`
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"account"`
	Plan         string   `json:"plan"`
	Quota        *float64 `json:"quota"`
	Monthly      *float64 `json:"monthly"`
	MonthlyShare *float64 `json:"monthlyShare"`
	Long         *float64 `json:"longterm"`
	LongShare    *float64 `json:"longtermShare"`
	Daily        *float64 `json:"daily"`
	Models       int      `json:"models"`
	Error        string   `json:"error,omitempty"`
}

func (p *Plugin) handlePanelState() (any, error) {
	var st panelState
	cred, doc, err := p.panelCredential()
	if err != nil {
		st.Error = "凭据不可用: " + err.Error()
	} else {
		if doc != nil {
			st.Account.Name = firstNonEmpty(doc.DisplayName, doc.Label, "—")
			st.Account.ID = doc.AccountID
			st.Account.Kind = doc.AuthKind
			if st.Account.Kind == "" {
				st.Account.Kind = "local"
			}
		}
		acct, wallets, e := fetchQuotaData(p, cred)
		if e != nil {
			st.Error = e.Error()
		} else {
			st.Plan = acct.Data.Plan.Name
			st.Quota = acct.Data.Quota.Remaining
			st.Monthly = wallets.Data.MonthlyCredits.TotalBalance
			st.Long = wallets.Data.LongtermCredits.TotalBalance
			st.Daily = wallets.Data.DailyCredits.TotalBalance
			authID := ""
			if doc != nil {
				authID = doc.AccountID
			}
			st.MonthlyShare, st.LongShare = walletRemaining(authID, wallets)
		}
	}
	modelDefsForPanel := modelDefs
	if cred != nil {
		modelDefsForPanel = p.discoverModelDefs(cred)
	}
	st.Models = len(buildModelInfos(modelDefsForPanel, strings.Trim(strings.TrimSpace(p.Config().ModelPrefix), "/")))
	body, _ := json.Marshal(st)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	return pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: body}, nil
}
