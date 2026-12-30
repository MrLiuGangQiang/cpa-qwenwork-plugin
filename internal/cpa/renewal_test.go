package cpa

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func TestRenewalSchedule(t *testing.T) {
	p := NewPlugin(nil)
	defer p.cancel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	for _, tc := range []struct {
		name, expiry, last, grant string
		wait                      time.Duration
	}{
		{"healthy", at(time.Hour), "", "", 50 * time.Minute},
		{"already expired", at(-time.Minute), "", "", 0},
		{"within lead", at(6 * time.Minute), "", "", 0},
		{"on boundary", at(10 * time.Minute), "", "", 0},
		{"unknown", "", "", "", 50 * time.Minute},
		{"unknown uses previous renewal", "invalid", at(-40 * time.Minute), "", 10 * time.Minute},
		{"short lived fresh token", at(4 * time.Minute), at(0), "", 2 * time.Minute},
		{"grant expires first", at(2 * time.Hour), "", at(14 * time.Minute), 4 * time.Minute},
		{"grant already near expiry", at(2 * time.Hour), "", at(5 * time.Minute), 0},
		{"fixed grant not rotated twice", at(time.Hour), at(0), at(5 * time.Minute), 50 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := credentialFile{Type: ProviderID, Token: "device", RefreshToken: "grant", ExpiresAt: tc.expiry, LastRefresh: tc.last, RefreshExpiresAt: tc.grant}
			var auth pluginapi.AuthData
			p.scheduleRenewal(&auth, doc, now)
			if !auth.NextRefreshAfter.Equal(now.Add(tc.wait)) || auth.Attributes["refresh_interval_seconds"] != strconv.Itoa(max(1, int(tc.wait/time.Second))) {
				t.Fatalf("unexpected schedule: %s, %v", auth.NextRefreshAfter, auth.Attributes)
			}
		})
	}
}

func TestRenewalExclusions(t *testing.T) {
	p, host := setupPanelAccount(t)
	useMockClient(t, func(*http.Request) (int, string) { t.Fatal("sent an ineligible credential"); return 500, "" })
	for _, tc := range []struct {
		name   string
		fields map[string]any
		noOp   bool
	}{
		{"disabled", map[string]any{"disabled": true}, true},
		{"local", map[string]any{"auth_kind": "local"}, true},
		{"legacy local", map[string]any{"auth_kind": "", "auth_dir": "test"}, true},
		{"desktop source", map[string]any{"key_source": "local"}, true},
		{"no grant", map[string]any{"refresh_token": ""}, false},
		{"expired grant", map[string]any{"refresh_token_expires_at": "2000-01-01T00:00:00Z"}, false},
		{"non-official origin", map[string]any{"origin": "https://example.invalid"}, false},
		{"foreign provider", map[string]any{"provider": "other"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := patchCredential(host.docs["private-idx"], tc.fields)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := p.handleAuthParse(marshalQwenWorkTest(t, pluginapi.AuthParseRequest{FileName: "qwenwork-test.json", RawJSON: raw}))
			if err != nil {
				t.Fatal(err)
			}
			a := parsed.(pluginapi.AuthParseResponse).Auth
			if !a.NextRefreshAfter.IsZero() || a.Attributes["refresh_interval_seconds"] != "" || (tc.name == "disabled" && !a.Disabled) {
				t.Fatal("ineligible auth scheduled")
			}
			res, err := p.handleAuthRefresh(marshalQwenWorkTest(t, pluginapi.AuthRefreshRequest{StorageJSON: raw, Attributes: map[string]string{"refresh_interval_seconds": "5"}}))
			if tc.noOp {
				if err != nil {
					t.Fatal(err)
				}
				a := res.(pluginapi.AuthRefreshResponse).Auth
				if !a.NextRefreshAfter.IsZero() || !bytes.Equal(a.StorageJSON, raw) || a.Attributes["refresh_interval_seconds"] != "0" {
					t.Fatal("changed skipped credential or retained interval")
				}
			} else if err == nil {
				t.Fatal("should not claim successful refresh")
			}
		})
	}
}

func TestRenewalLoginParseAndHostRefresh(t *testing.T) {
	p, host := setupPanelAccount(t)
	exp := time.Now().Truncate(time.Second).Add(2 * time.Hour)
	end := exp.Add(24 * time.Hour).Format(time.RFC3339)
	calls := 0
	useMockClient(t, func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/v1/deviceToken/poll":
			return 200, fmt.Sprintf(`{"token":"private-token","refresh_token":"private-refresh","expires_at":%q}`, exp.Format(time.RFC3339))
		case "/api/v1/adapter/user/account-context":
			return 200, `{"data":{"user":{"id":"test-user"}}}`
		case "/api/v1/deviceToken/refresh":
			calls++
			var body map[string]string
			if req.Method != "POST" || req.URL.String() != defaultOrigin+"/api/v1/deviceToken/refresh" || req.Header.Get("Authorization") != "" || json.NewDecoder(req.Body).Decode(&body) != nil || len(body) != 3 || body["refresh_token"] != "private-refresh" || body["client_id"] != oauthClientID || body["redirect_uri"] != oauthRedirect {
				t.Fatal("unexpected refresh request")
			}
			return 200, fmt.Sprintf(`{"device_token":"private-new","expires_at":%q}`, exp.Format(time.RFC3339))
		}
		t.Fatal("unexpected endpoint")
		return 500, ""
	})
	check := func(auth pluginapi.AuthData) {
		t.Helper()
		seconds, err := strconv.Atoi(auth.Attributes["refresh_interval_seconds"])
		if err != nil || seconds < 6500 || seconds > 6600 || !auth.NextRefreshAfter.Equal(exp.Add(-10*time.Minute)) || auth.Metadata["auth_kind"] != "oauth" {
			t.Fatalf("bad host schedule: %v %v", auth.NextRefreshAfter, auth.Attributes)
		}
		if strings.Contains(fmt.Sprint(auth.Metadata, auth.Attributes), "private-") {
			t.Fatal("leaked credential into host metadata")
		}
	}
	start, err := p.handleAuthLoginStart(nil)
	if err != nil {
		t.Fatal(err)
	}
	poll, err := p.handleAuthLoginPoll(marshalQwenWorkTest(t, pluginapi.AuthLoginPollRequest{State: start.(pluginapi.AuthLoginStartResponse).State}))
	if err != nil {
		t.Fatal(err)
	}
	check(poll.(pluginapi.AuthLoginPollResponse).Auth)
	raw, err := patchCredential(host.docs["private-idx"], map[string]any{"expires_at": exp.Format(time.RFC3339), "refresh_token_expires_at": end, "uid": "test-user"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := p.HandleMethod(pluginabi.MethodAuthParse, marshalQwenWorkTest(t, pluginapi.AuthParseRequest{RawJSON: raw}))
	if err != nil {
		t.Fatal(err)
	}
	check(parsed.(pluginapi.AuthParseResponse).Auth)
	result, err := p.HandleMethod(pluginabi.MethodAuthRefresh, marshalQwenWorkTest(t, pluginapi.AuthRefreshRequest{AuthID: "private-id", StorageJSON: raw}))
	if err != nil {
		t.Fatal(err)
	}
	refresh := result.(pluginapi.AuthRefreshResponse)
	check(refresh.Auth)
	var doc credentialFile
	if json.Unmarshal(refresh.Auth.StorageJSON, &doc) != nil || doc.Token != "private-new" || doc.RefreshToken != "private-refresh" || doc.RefreshExpiresAt != end || doc.LastRefresh == "" || !refresh.NextRefreshAfter.Equal(refresh.Auth.NextRefreshAfter) || calls != 1 || host.saveCount != 0 {
		t.Fatal("host renewal lost token fields or recursively saved")
	}
	for _, want := range []string{`"extension":1234567890123456789`, `"excluded_models":["glm-*","legacy"]`} {
		if !strings.Contains(string(refresh.Auth.StorageJSON), want) {
			t.Fatalf("lost %s", want)
		}
	}
}

func patchRenewalTestAccount(t *testing.T, host *fakeAccountHost, patch map[string]any) []byte {
	t.Helper()
	host.mu.Lock()
	defer host.mu.Unlock()
	raw, err := patchCredential(host.docs["private-idx"], patch)
	if err != nil {
		t.Fatal(err)
	}
	host.docs["private-idx"] = raw
	return raw
}

func TestRenewalConcurrentRequestsAndHostShareExchange(t *testing.T) {
	p, host := setupPanelAccount(t)
	raw := patchRenewalTestAccount(t, host, map[string]any{"expires_at": "2000-01-01T00:00:00Z"})
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	useMockClient(t, func(req *http.Request) (int, string) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return 200, `{"token":"new-access","refresh_token":"new-grant"}`
	})
	var wg sync.WaitGroup
	request := marshalQwenWorkTest(t, pluginapi.AuthRefreshRequest{AuthID: "private-id", StorageJSON: raw})
	wg.Go(func() {
		res, err := p.handleAuthRefresh(request)
		if err != nil || !bytes.Contains(res.(pluginapi.AuthRefreshResponse).Auth.StorageJSON, []byte("new-grant")) {
			t.Errorf("host refresh failed: %v", err)
		}
	})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("no refresh started")
	}
	for range 16 {
		wg.Go(func() {
			use := storedUse("private-id", "", raw, nil)
			cred, err := use.prepare(p, false)
			if err != nil || cred.token != "new-access" || use.record.Doc.RefreshToken != "new-grant" {
				t.Errorf("concurrent renewal failed: %v", err)
			}
		})
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 || host.saveCount != 1 {
		t.Fatalf("exchanges %d, saves %d", calls.Load(), host.saveCount)
	}
}

func TestRenewalPreservesConcurrentEdits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		patch     map[string]any
		allowSave bool
	}{
		{"new model rule", map[string]any{"excluded_models": []string{"new-rule"}}, true},
		{"disabled", map[string]any{"disabled": true}, false},
		{"new login", map[string]any{"token": "reauthed", "refresh_token": "replacement"}, false},
		{"replaced account", map[string]any{"uid": "different-user"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, host := setupPanelAccount(t)
			record, err := p.editableAccount("private-idx")
			if err != nil {
				t.Fatal(err)
			}
			useMockClient(t, func(*http.Request) (int, string) {
				patchRenewalTestAccount(t, host, tc.patch)
				return 200, `{"token":"new-access","refresh_token":"new-grant"}`
			})
			next, err := p.renewStored(record)
			if tc.allowSave {
				if err != nil || host.saveCount != 1 || next.Doc.Token != "new-access" || !strings.Contains(string(host.docs["private-idx"]), "new-rule") {
					t.Fatal("renewal discarded concurrent edit")
				}
			} else if err == nil || host.saveCount != 0 {
				t.Fatal("overwrote changed credential")
			}
		})
	}
}

func TestRenewalRetriesSaveWithoutReusingGrant(t *testing.T) {
	p, host := setupPanelAccount(t)
	raw := patchRenewalTestAccount(t, host, map[string]any{"token": "", "refresh_token_expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	count := 0
	useMockClient(t, func(*http.Request) (int, string) {
		count++
		return 200, `{"token":"new-token","refresh_token":"new-grant"}`
	})
	host.saveErr = errors.New("private-host-error")
	first := storedUse("private-id", "private-idx", raw, nil)
	if _, err := first.prepare(p, false); err == nil || strings.Contains(err.Error(), "private") || !bytes.Equal(host.docs["private-idx"], raw) {
		t.Fatal("failed save not handled safely")
	}
	host.saveErr = nil
	second := storedUse("private-id", "private-idx", raw, nil)
	cred, err := second.prepare(p, false)
	if err != nil || cred.token != "new-token" || second.record.Doc.RefreshToken != "new-grant" || second.record.Doc.RefreshExpiresAt != "" || count != 1 || host.saveCount != 2 {
		t.Fatalf("retry failed: %v, calls = %d", err, count)
	}
}

func TestRenewalQuotaRetriesUnauthorizedOnlyOnce(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		retryStatus int
		renew       bool
	}{
		{"recover 401", 401, 200, true}, {"recover 403", 403, 200, true}, {"second rejection", 401, 401, true},
		{"rate limited", 429, 0, false}, {"gateway failure", 503, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, host := setupPanelAccount(t)
			requests, grants := 0, 0
			useMockClient(t, func(req *http.Request) (int, string) {
				switch req.URL.Path {
				case "/api/v1/adapter/user/account-context":
					requests++
					if requests == 1 {
						return tc.status, "private-error"
					}
					if req.Header.Get("Authorization") != "Bearer renewed" {
						t.Fatal("retry used stale access token")
					}
					return tc.retryStatus, `{"data":{"plan":{"name":"new-plan"}}}`
				case "/api/v1/deviceToken/refresh":
					grants++
					return 200, `{"token":"renewed","refresh_token":"new-grant"}`
				case "/api/v1/adapter/user/wallets":
					return 200, `{}`
				}
				t.Fatal("unexpected URL")
				return 500, ""
			})
			_, err := p.handleQuotaFetch(marshalQwenWorkTest(t, pluginapi.QuotaFetchRequest{AuthID: "private-id", AuthIndex: "private-idx", StorageJSON: host.docs["private-idx"]}))
			if (err == nil) != (tc.retryStatus == 200) || (grants == 1) != tc.renew || grants > 1 || requests != 1+grants || host.saveCount != grants {
				t.Fatalf("quota: %v, exchanges=%d requests=%d", err, grants, requests)
			}
		})
	}
}

func TestRenewalDashboardStatus(t *testing.T) {
	for _, tc := range []struct {
		name           string
		expiry         time.Duration
		status         int
		reauth, usable bool
	}{
		{"expired access renewed", -time.Hour, 200, false, true},
		{"early transient failure keeps access", time.Minute, 503, false, true},
		{"expired transient failure", -time.Minute, 503, false, false},
		{"revoked grant", -time.Minute, 401, true, false},
		{"expired grant", -time.Minute, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, host := setupPanelAccount(t)
			patch := map[string]any{"expires_at": time.Now().Add(tc.expiry).Format(time.RFC3339)}
			if tc.status == 0 {
				patch["refresh_token_expires_at"] = "2000-01-01T00:00:00Z"
			}
			patchRenewalTestAccount(t, host, patch)
			exp := time.Now().Add(time.Hour).Truncate(time.Second)
			attempts := 0
			useMockClient(t, func(req *http.Request) (int, string) {
				switch req.URL.Path {
				case "/api/v1/deviceToken/refresh":
					attempts++
					if tc.status != 200 {
						return tc.status, "private-upstream-error"
					}
					return 200, fmt.Sprintf(`{"token":"renewed-access","refresh_token":"rotated-grant","expires_at":%q}`, exp.Format(time.RFC3339))
				case "/api/v1/adapter/user/account-context", "/api/v1/adapter/user/wallets":
					want := "Bearer private-token"
					if tc.status == 200 {
						want = "Bearer renewed-access"
					}
					if !tc.usable || req.Header.Get("Authorization") != want {
						t.Fatal("used invalid token")
					}
					return 200, `{"data":{"plan":{"name":"test"}}}`
				}
				t.Fatal("unexpected call")
				return 500, ""
			})
			for range 2 {
				account := p.buildDashboardAccount(host.entries[0], false)
				if account.NeedsReauth != tc.reauth || account.CanRefresh == tc.reauth || (account.Error == "") != tc.usable || (account.Plan == "test") != tc.usable || (account.RenewalError != "") != (tc.status >= 400) {
					t.Fatalf("bad renewal state: %+v", account)
				}
				if tc.status == 200 && (account.TokenExpired || account.LastRefresh == "" || account.RenewalAt != exp.Add(-10*time.Minute).Format(time.RFC3339)) {
					t.Fatal("stale panel after rotation")
				}
				text := string(marshalQwenWorkTest(t, account))
				for _, secret := range []string{"private-token", "private-refresh", "private-upstream-error", "renewed-access", "rotated-grant"} {
					if strings.Contains(text, secret) {
						t.Fatal("leaked renewal secrets")
					}
				}
			}
			if (attempts == 0) != (tc.status == 0) || attempts > 1 || (host.saveCount == 1) != (tc.status == 200) {
				t.Fatalf("attempts=%d saves=%d", attempts, host.saveCount)
			}
		})
	}
}

func TestRenewalExecutorTicketAndDeviceAreSeparate(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		mint, renew, chat                           int
		wantMints, wantGrants, wantChat, wantStatus int
	}{
		{"mint rejects OAuth", 401, 200, 200, 2, 1, 1, 200},
		{"MaaS rejects ticket", 200, 0, 401, 2, 0, 2, 200},
		{"refresh outage", 403, 503, 0, 1, 1, 0, 502},
		{"revoked", 401, 401, 0, 1, 1, 0, 401},
		{"mint outage", 503, 0, 0, 1, 0, 0, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, host := setupPanelAccount(t)
			for _, token := range []string{"private-token", "renewed-device"} {
				cred := &credential{origin: defaultOrigin, token: token}
				invalidateSession(cred)
				t.Cleanup(func() { invalidateSession(cred) })
			}
			var chats atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer maas-ticket" {
					t.Error("incorrect chat request")
				}
				if chats.Add(1) == 1 && tc.chat != 200 {
					w.WriteHeader(tc.chat)
					return
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
			}))
			defer server.Close()
			grants, mints := 0, 0
			useMockClient(t, func(req *http.Request) (int, string) {
				switch req.URL.Path {
				case "/api/v1/deviceToken/refresh":
					grants++
					if tc.renew != 200 {
						return tc.renew, "private-upstream-error"
					}
					return 200, `{"token":"renewed-device","refresh_token":"new-grant"}`
				case "/api/desktop-sessions":
					mints++
					if mints == 1 && tc.mint != 200 {
						return tc.mint, "private-upstream-error"
					}
					if grants != 0 && req.Header.Get("Authorization") != "Bearer renewed-device" {
						t.Fatal("mint retried with stale device")
					}
					return 200, fmt.Sprintf(`{"access_token":"maas-ticket","base_url":%q,"ttl_ms":7200000}`, server.URL)
				}
				t.Fatal("unexpected endpoint")
				return 500, ""
			})
			_, err := p.handleExecute(marshalQwenWorkTest(t, pluginapi.ExecutorRequest{AuthID: "private-id", Model: "qwenwork/flash", Payload: []byte(`{"messages":[]}`), StorageJSON: host.docs["private-idx"]}))
			status := 200
			if err != nil {
				var detail *pluginabi.Error
				if !errors.As(err, &detail) || strings.Contains(err.Error(), "private") {
					t.Fatalf("unexpected error: %v", err)
				}
				status = detail.HTTPStatus
			}
			if status != tc.wantStatus || int(chats.Load()) != tc.wantChat || grants != tc.wantGrants || mints != tc.wantMints || (host.saveCount == 1) != (tc.renew == 200) {
				t.Fatalf("status=%d mints=%d grants=%d chats=%d saves=%d err=%v", status, mints, grants, chats.Load(), host.saveCount, err)
			}
		})
	}
}

func TestRenewalSkipsUnwritableOrDisabledAccounts(t *testing.T) {
	p, host := setupPanelAccount(t)
	raw := patchRenewalTestAccount(t, host, map[string]any{"expires_at": "2000-01-01T00:00:00Z"})
	useMockClient(t, func(*http.Request) (int, string) {
		t.Fatal("used a grant that could not be saved")
		return 500, ""
	})
	for _, use := range []credentialUse{
		storedUse("private-id", "private-idx", raw, map[string]any{"disabled": true}),
		storedUse("unknown", "", raw, nil),
		storedUse("private-id", "bad-index", raw, nil),
		storedUse("private-id", "private-idx", []byte("invalid"), nil),
	} {
		if _, err := use.prepare(p, false); err == nil || host.saveCount != 0 {
			t.Fatal("should reject unusable storage")
		}
	}
}

func TestRenewalInvalidResponseAndCancellation(t *testing.T) {
	for _, response := range []string{`{"token":"expired","expires_at":"2000-01-01T00:00:00Z"}`, `{"refresh_token":"unusable"}`, `not-json`} {
		p, host := setupPanelAccount(t)
		useMockClient(t, func(*http.Request) (int, string) { return 200, response })
		use := storedUse("private-id", "private-idx", host.docs["private-idx"], nil)
		if _, err := use.prepare(p, true); err == nil || host.saveCount != 0 {
			t.Fatal("saved unusable response")
		}
	}
	p, host := setupPanelAccount(t)
	useMockClient(t, func(req *http.Request) (int, string) { t.Fatal("exchanged grant after shutdown"); return 500, "" })
	p.cancel()
	use := storedUse("private-id", "private-idx", host.docs["private-idx"], nil)
	if _, err := use.prepare(p, true); err == nil || host.saveCount != 0 {
		t.Fatal("did not respect cancellation")
	}
}

func TestAutoRenewGlobalSwitch(t *testing.T) {
	p, host := setupPanelAccount(t)
	if !p.Config().AutoRenew || !ParsePluginConfig([]byte("quota_refresh_minutes: 0")).AutoRenew {
		t.Fatal("automatic renewal must default to on even if quota polling is off")
	}
	reconfigure := func(value string) {
		t.Helper()
		payload := map[string][]byte{"config_yaml": []byte("auto_renew: " + value + "\nquota_refresh_minutes: 15\n")}
		res, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, marshalQwenWorkTest(t, payload))
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range res.(rpcRegistration).Metadata.ConfigFields {
			if field.Name == "auto_renew" && field.Type == pluginapi.ConfigFieldTypeBoolean && field.Default == true {
				return
			}
		}
		t.Fatal("auto_renew must be advertised as a boolean")
	}
	reconfigure("false # off")
	if cfg := p.Config(); cfg.AutoRenew || cfg.panelSettings()["auto_renew"] != false || cfg.QuotaRefreshMinutes != 15 || ParsePluginConfig([]byte(`auto_renew: "false"`)).AutoRenew {
		t.Fatal("renewal setting was not applied independently of quota polling")
	}
	var exchanges, queries int
	useMockClient(t, func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/v1/deviceToken/refresh":
			exchanges++
			return 200, fmt.Sprintf(`{"token":"access-%d","refresh_token":"grant-%d","expires_at":%q}`, exchanges, exchanges, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/api/v1/adapter/user/account-context":
			queries++
			return 401, "denied"
		default:
			t.Fatalf("unexpected request: %s", req.URL.Path)
			return 500, ""
		}
	})
	parse := func(raw []byte) pluginapi.AuthData {
		t.Helper()
		res, err := p.handleAuthParse(marshalQwenWorkTest(t, pluginapi.AuthParseRequest{RawJSON: raw}))
		if err != nil {
			t.Fatal(err)
		}
		return res.(pluginapi.AuthParseResponse).Auth
	}
	near := patchRenewalTestAccount(t, host, map[string]any{"expires_at": time.Now().Add(5 * time.Minute).Format(time.RFC3339)})
	if a := parse(near); !a.NextRefreshAfter.IsZero() || a.Attributes["refresh_interval_seconds"] != "" {
		t.Fatal("scheduled while disabled")
	}
	// A job may already have been queued before the host reloaded the setting.
	res, err := p.handleAuthRefresh(marshalQwenWorkTest(t, pluginapi.AuthRefreshRequest{StorageJSON: near, Attributes: map[string]string{"refresh_interval_seconds": "900"}}))
	if err != nil {
		t.Fatal(err)
	}
	stale := res.(pluginapi.AuthRefreshResponse)
	if stale.Auth.Disabled || !stale.NextRefreshAfter.IsZero() || stale.Auth.Attributes["refresh_interval_seconds"] != "0" || !bytes.Equal(stale.Auth.StorageJSON, near) {
		t.Fatal("queued callback modified or rescheduled the credential")
	}
	use := storedUse("private-id", "private-idx", near, nil)
	cred, err := use.prepare(p, false)
	if err != nil || cred.token != "private-token" {
		t.Fatal("valid access should remain usable")
	}
	_, _, _, err = use.quota(p)
	var detail *pluginabi.Error
	if !errors.As(err, &detail) || detail.Code != "manual_refresh_required" || queries != 1 || use.attempted {
		t.Fatal("unexpected retry of rejected grant while off")
	}
	past := "2000-01-01T00:00:00Z"
	patchRenewalTestAccount(t, host, map[string]any{"expires_at": past})
	a := p.buildDashboardAccount(host.entries[0], false)
	if !a.CanRefresh || a.NeedsReauth || a.RenewalAt != "" || !a.TokenExpired || !strings.Contains(a.Error, "手动刷新") || exchanges != 0 || queries != 1 || host.saveCount != 0 {
		t.Fatalf("incorrect paused state: %+v", a)
	}
	manual := managementCall(t, p, "POST", managementBasePath+"/account/refresh", nil, []byte(`{"auth_index":"private-idx"}`))
	if manual.StatusCode != 200 || exchanges != 1 || host.saveCount != 1 {
		t.Fatal("manual refresh blocked by switch")
	}
	reconfigure("true")
	expired := patchRenewalTestAccount(t, host, map[string]any{"expires_at": past})
	if a := parse(expired); a.NextRefreshAfter.IsZero() || a.Attributes["refresh_interval_seconds"] == "" {
		t.Fatal("automatic scheduling did not resume")
	}
	use = storedUse("private-id", "private-idx", expired, nil)
	if cred, err := use.prepare(p, false); err != nil || cred.token != "access-2" || exchanges != 2 || host.saveCount != 2 {
		t.Fatal("proactive renewal did not resume")
	}
}

func TestRenewalOnlyDashboardDoesNotFetchQuotaOrRefresh(t *testing.T) {
	p, host := setupPanelAccount(t)
	raw := patchRenewalTestAccount(t, host, map[string]any{"expires_at": "2000-01-01T00:00:00Z"})
	var requests atomic.Int32
	useMockClient(t, func(req *http.Request) (int, string) { requests.Add(1); return 503, "private-error-body" })
	read := func() dashboardAccount {
		t.Helper()
		response := managementCall(t, p, http.MethodGet, managementBasePath+"/dashboard?renewal_only=1", nil, nil)
		var data dashboardResponse
		if response.StatusCode != 200 || json.Unmarshal(response.Body, &data) != nil || len(data.Accounts) != 1 || data.Settings["auto_renew"] != true || data.ServerTime == "" {
			t.Fatal("missing renewal snapshot")
		}
		for _, s := range []string{"private-token", "private-refresh", "private-error-body"} {
			if bytes.Contains(response.Body, []byte(s)) {
				t.Fatal("exposed secret")
			}
		}
		return data.Accounts[0]
	}
	a := read()
	if !a.TokenExpired || !a.CanRefresh || a.RenewalAt == "" || a.Quota != nil || requests.Load() != 0 || host.saveCount != 0 || len(p.history.data.Events) != 0 {
		t.Fatal("countdown read had side effects")
	}
	_, err := p.handleAuthRefresh(marshalQwenWorkTest(t, pluginapi.AuthRefreshRequest{StorageJSON: raw}))
	if err == nil {
		t.Fatal("expected simulated background failure")
	}
	if a = read(); a.RenewalError == "" || a.NeedsReauth || requests.Load() != 1 {
		t.Fatal("background failure missing from read-only result")
	}
	patchRenewalTestAccount(t, host, map[string]any{"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "token": "replacement"})
	if a = read(); a.RenewalError != "" || a.TokenExpired || requests.Load() != 1 || host.saveCount != 0 || len(p.history.data.Events) != 1 {
		t.Fatal("stale failure or unexpected activity on read-only dashboard")
	}
}
