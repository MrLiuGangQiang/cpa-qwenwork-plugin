package cpa

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type quotaBucketExpectation struct {
	window      string
	description string
	fraction    float64
	resetTime   string
}

func TestQuotaFetchWalletShares(t *testing.T) {
	cstZone := time.FixedZone("CST", 8*3600)
	now := time.Now().In(cstZone).Truncate(time.Second)
	futureValidTo := now.Add(15 * 24 * time.Hour).Format(time.RFC3339)
	monthlySecondaryValidTo := now.Add(28 * 24 * time.Hour).Format(time.RFC3339)
	longtermValidTo := now.Add(90 * 24 * time.Hour).Format(time.RFC3339)
	dailyValidTo := now.Add(20 * time.Hour).Format(time.RFC3339)
	futureDueDate := now.Add(30 * 24 * time.Hour).Format(time.RFC3339)
	enterpriseResetAt := now.Add(10 * 24 * time.Hour).Format(time.RFC3339)
	topLevelResetAt := now.Add(12 * 24 * time.Hour).Format(time.RFC3339)
	planRefreshAt := now.Add(20 * 24 * time.Hour).Format(time.RFC3339)
	nextDayReset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, cstZone).Format(time.RFC3339)
	defaultPeaks := `{"peaks":{"fixture:月度":100,"fixture:长期":2000}}`
	zeroWallets := `{"data":{"active_wallets":{"wallets":[]},"monthly_credits":{"total_balance":0},"longterm_credits":{"total_balance":0},"daily_credits":{"total_balance":0}}}`

	testCases := []struct {
		name             string
		account          string
		wallets          string
		walletStatus     int
		enterpriseBody   string
		enterpriseStatus int
		peaks            string
		wantSummary      []pluginapi.QuotaMetric
		wantBuckets      []quotaBucketExpectation
	}{
		{
			name:           "enterprise shared pool uses enterprise quota reset time",
			account:        `{"data":{"plan":{"name":"企业基础版","user_type":"enterprise","is_personal_version":false,"next_due_date":"` + futureDueDate + `"},"quota":{"remaining":832263.196,"total":1000000,"used":946.7,"exceeded":false}}}`,
			wallets:        zeroWallets,
			enterpriseBody: `{"code":"ok","data":{"next_used_reset_at":"` + enterpriseResetAt + `"}}`,
			wantSummary:    nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "企业共享余额 832263.20 积分 · 总额 1000000.00 · 个人已用 946.70", fraction: 0.8323, resetTime: enterpriseResetAt},
			},
		},
		{
			name:           "enterprise shared pool accepts top-level camelCase reset time",
			account:        `{"data":{"quota":{"remaining":60,"total":100,"used":40,"exceeded":false}}}`,
			wallets:        zeroWallets,
			enterpriseBody: `{"nextUsedResetAt":"` + topLevelResetAt + `"}`,
			wantSummary:    nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "企业共享余额 60.00 积分 · 总额 100.00 · 个人已用 40.00", fraction: 0.6, resetTime: topLevelResetAt},
			},
		},
		{
			name:             "enterprise shared pool falls back to plan date when enterprise quota fails",
			account:          `{"data":{"plan":{"next_due_date":"` + futureDueDate + `"},"quota":{"remaining":60,"total":100,"used":40,"exceeded":false}}}`,
			walletStatus:     http.StatusBadGateway,
			enterpriseStatus: http.StatusBadGateway,
			wantSummary:      nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "企业共享余额 60.00 积分 · 总额 100.00 · 个人已用 40.00", fraction: 0.6, resetTime: futureDueDate},
			},
		},
		{
			name:           "enterprise shared pool falls back when reset field is missing",
			account:        `{"data":{"plan":{"next_due_date":"` + futureDueDate + `"},"quota":{"remaining":60,"total":100,"used":40,"exceeded":false}}}`,
			wallets:        zeroWallets,
			enterpriseBody: `{"code":"ok","data":{}}`,
			wantSummary:    nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "企业共享余额 60.00 积分 · 总额 100.00 · 个人已用 40.00", fraction: 0.6, resetTime: futureDueDate},
			},
		},
		{
			name:        "exceeded enterprise shared pool renders an exhausted bucket",
			account:     `{"data":{"quota":{"remaining":0,"total":1000,"used":1000,"exceeded":true}}}`,
			wallets:     zeroWallets,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "企业共享余额 0.00 积分 · 总额 1000.00 · 个人已用 1000.00", fraction: 0},
			},
		},
		{
			name:    "personal wallets match combined buckets and expose exact expiries",
			account: `{"data":{"quota":{"remaining":919.9989,"total":null,"used":null}}}`,
			wallets: `{"data":{"active_wallets":{"wallets":[` +
				`{"balance":20,"valid_to":"` + dailyValidTo + `"},` +
				`{"balance":99.9989,"valid_to":"` + futureValidTo + `"},` +
				`{"balance":500,"valid_to":"` + monthlySecondaryValidTo + `"},` +
				`{"balance":300,"valid_to":"` + longtermValidTo + `"}` +
				`],"total":4},"monthly_credits":{"total_balance":599.9989},"longterm_credits":{"total_balance":300},"daily_credits":{"total_balance":20}}}`,
			peaks:       `{"peaks":{"fixture:每日":100,"fixture:月度":1000,"fixture:长期":600}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "每日积分", description: "余额 20.00 积分 · 剩余约 20%", fraction: 0.2, resetTime: dailyValidTo},
				{window: "月度订阅积分", description: "余额 600.00 积分 · 剩余约 60%", fraction: 0.6, resetTime: futureValidTo},
				{window: "其他积分", description: "余额 300.00 积分 · 剩余约 50%", fraction: 0.5, resetTime: longtermValidTo},
			},
		},
		{
			name:        "free plan anchors resetTime from active_wallets and shows nonzero longterm bucket without duplicate summary",
			account:     `{"data":{"quota":{"remaining":2075.1254,"total":null,"used":null}}}`,
			wallets:     `{"data":{"active_wallets":{"wallets":[{"balance":100,"valid_to":"` + futureValidTo + `"}],"total":1},"monthly_credits":{"total_balance":100},"longterm_credits":{"total_balance":1975.1254},"daily_credits":{"total_balance":0}}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "余额 100.00 积分 · 剩余约 100%", fraction: 1, resetTime: futureValidTo},
				{window: "其他积分", description: "余额 1975.13 积分 · 剩余约 99%", fraction: 0.9876},
			},
		},
		{
			name:        "daily credits fall back to next midnight when wallets are unavailable",
			account:     `{"data":{"quota":{"remaining":30,"total":null,"used":null}}}`,
			wallets:     `{"data":{"monthly_credits":{"total_balance":0},"longterm_credits":{"total_balance":0},"daily_credits":{"total_balance":30}}}`,
			peaks:       `{"peaks":{"fixture:每日":100,"fixture:月度":100,"fixture:长期":100}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "每日积分", description: "余额 30.00 积分 · 剩余约 30%", fraction: 0.3, resetTime: nextDayReset},
				{window: "月度订阅积分", description: "余额 0.00 积分 · 剩余约 0%", fraction: 0},
			},
		},
		{
			name:        "truncated active wallet page falls back instead of guessing expiry",
			account:     `{"data":{"plan":{"next_refresh_date":"` + planRefreshAt + `"},"quota":{"remaining":1100,"total":null,"used":null}}}`,
			wallets:     `{"data":{"active_wallets":{"wallets":[{"balance":500,"valid_to":"` + futureValidTo + `"},{"balance":300,"valid_to":"` + longtermValidTo + `"}],"total":5},"monthly_credits":{"total_balance":800},"longterm_credits":{"total_balance":300},"daily_credits":{"total_balance":0}}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "余额 800.00 积分 · 剩余约 100%", fraction: 1, resetTime: planRefreshAt},
				{window: "其他积分", description: "余额 300.00 积分 · 剩余约 15%", fraction: 0.15},
			},
		},
		{
			name:        "known zero monthly still has monthly window and nonzero longterm bucket",
			account:     `{"data":{"quota":{"remaining":100,"total":150}}}`,
			wallets:     `{"data":{"monthly_credits":{"total_balance":0},"longterm_credits":{"total_balance":100}}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "余额 0.00 积分 · 剩余约 0%", fraction: 0},
				{window: "其他积分", description: "余额 100.00 积分 · 剩余约 5%", fraction: 0.05},
			},
		},
		{
			name:        "zero longterm balance folds empty other bucket and keeps clean monthly window",
			account:     `{"data":{"quota":{"remaining":0}}}`,
			wallets:     `{"data":{"monthly_credits":{"total_balance":0},"longterm_credits":{"total_balance":0},"daily_credits":{"total_balance":0}}}`,
			wantSummary: nil,
			wantBuckets: []quotaBucketExpectation{
				{window: "月度订阅积分", description: "余额 0.00 积分 · 剩余约 0%", fraction: 0},
			},
		},
		{
			name:        "missing wallet has no progress buckets",
			account:     `{"data":{"quota":{}}}`,
			wallets:     `{"data":{"monthly_credits":{"total_balance":null},"longterm_credits":{"total_balance":10}}}`,
			wantSummary: []pluginapi.QuotaMetric{},
		},
		{
			name:         "wallet request failure preserves fallback account balance in summary",
			account:      `{"data":{"quota":{"remaining":30}}}`,
			walletStatus: http.StatusBadGateway,
			wantSummary: []pluginapi.QuotaMetric{
				{Key: "remaining", Label: "可用总额", Value: 30, Unit: "积分", Format: "number"},
			},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			cacheDir := t.TempDir()
			t.Setenv("LOCALAPPDATA", cacheDir)
			t.Setenv("XDG_CACHE_HOME", cacheDir)
			t.Setenv("HOME", cacheDir)
			peaks := testCase.peaks
			if peaks == "" {
				peaks = defaultPeaks
			}
			if err := os.WriteFile(baselinePath(), []byte(peaks), 0o644); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/api/v1/adapter/user/account-context":
					_, _ = io.WriteString(writer, testCase.account)
				case "/api/v1/adapter/user/wallets":
					if testCase.walletStatus != 0 {
						writer.WriteHeader(testCase.walletStatus)
						return
					}
					_, _ = io.WriteString(writer, testCase.wallets)
				case "/api/v1/adapter/biz/settings/enterprise/quota":
					if testCase.enterpriseStatus != 0 {
						writer.WriteHeader(testCase.enterpriseStatus)
						return
					}
					if testCase.enterpriseBody == "" {
						http.NotFound(writer, request)
						return
					}
					_, _ = io.WriteString(writer, testCase.enterpriseBody)
				default:
					t.Errorf("unexpected upstream path %q", request.URL.Path)
					http.NotFound(writer, request)
				}
			}))
			defer server.Close()
			storage, err := json.Marshal(credentialFile{Token: "fixture", Origin: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(pluginapi.QuotaFetchRequest{AuthID: "fixture", StorageJSON: storage})
			if err != nil {
				t.Fatal(err)
			}
			plugin := NewPlugin(nil)
			defer plugin.cancel()
			result, err := plugin.handleQuotaFetch(raw)
			if err != nil {
				t.Fatal(err)
			}
			quota := result.(pluginapi.QuotaFetchResponse)
			if !reflect.DeepEqual(quota.Summary, testCase.wantSummary) {
				t.Fatalf("unexpected summary: %+v; want %+v", quota.Summary, testCase.wantSummary)
			}
			if len(testCase.wantBuckets) == 0 {
				if len(quota.Groups) != 0 {
					t.Fatalf("unexpected quota groups: %+v", quota.Groups)
				}
				return
			}
			if len(quota.Groups) != 1 || quota.Groups[0].DisplayName != "" || len(quota.Groups[0].Buckets) != len(testCase.wantBuckets) {
				t.Fatalf("unexpected quota groups: %+v", quota.Groups)
			}
			for index, want := range testCase.wantBuckets {
				bucket := quota.Groups[0].Buckets[index]
				if bucket.Window != want.window || bucket.Description != want.description || math.Abs(bucket.RemainingFraction-want.fraction) > 1e-9 {
					t.Fatalf("bucket %d = %+v; want %+v", index, bucket, want)
				}
				switch {
				case want.resetTime != "":
					if bucket.ResetTime != want.resetTime {
						t.Fatalf("bucket %d ResetTime = %q, want %q", index, bucket.ResetTime, want.resetTime)
					}
				case want.window == "月度订阅积分" || want.window == "每日积分":
					if bucket.ResetTime == "" {
						t.Fatalf("bucket %d expected non-empty ResetTime", index)
					}
				default:
					if bucket.ResetTime != "" {
						t.Fatalf("bucket %d ResetTime = %q, want empty", index, bucket.ResetTime)
					}
				}
			}
		})
	}
}

func TestWalletValidToForBalance(t *testing.T) {
	cstZone := time.FixedZone("CST", 8*3600)
	now := time.Now().In(cstZone).Truncate(time.Second)
	at := func(days int) string { return now.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339) }
	wallet := func(balance float64, validTo string) activeWallet {
		return activeWallet{Balance: &balance, ValidTo: validTo}
	}
	walletsWith := func(total int, rows ...activeWallet) walletsResponse {
		var out walletsResponse
		out.Data.ActiveWallets.Total = total
		out.Data.ActiveWallets.Wallets = rows
		return out
	}

	t.Run("combines multiple wallets for one bucket", func(t *testing.T) {
		wallets := walletsWith(3,
			wallet(99.9989, at(15)),
			wallet(500, at(28)),
			wallet(300, at(90)),
		)
		got, ok := walletValidToForBalance(wallets, 599.9989, now, cstZone)
		if !ok || got.Format(time.RFC3339) != at(15) {
			t.Fatalf("matched = %v, %v; want %s", got.Format(time.RFC3339), ok, at(15))
		}
	})

	t.Run("prefers exact single wallet", func(t *testing.T) {
		wallets := walletsWith(3,
			wallet(100, at(1)),
			wallet(200, at(2)),
			wallet(300, at(30)),
		)
		got, ok := walletValidToForBalance(wallets, 300, now, cstZone)
		if !ok || got.Format(time.RFC3339) != at(30) {
			t.Fatalf("matched = %v, %v; want %s", got.Format(time.RFC3339), ok, at(30))
		}
	})

	t.Run("returns earliest expiry among matching subsets", func(t *testing.T) {
		wallets := walletsWith(4,
			wallet(40, at(1)),
			wallet(60, at(2)),
			wallet(30, at(3)),
			wallet(70, at(4)),
		)
		got, ok := walletValidToForBalance(wallets, 100, now, cstZone)
		if !ok || got.Format(time.RFC3339) != at(1) {
			t.Fatalf("matched = %v, %v; want %s", got.Format(time.RFC3339), ok, at(1))
		}
	})

	t.Run("truncated page is not trusted", func(t *testing.T) {
		wallets := walletsWith(3, wallet(100, at(15)))
		if got, ok := walletValidToForBalance(wallets, 100, now, cstZone); ok {
			t.Fatalf("unexpected match %s for truncated page", got.Format(time.RFC3339))
		}
	})

	t.Run("expired and invalid wallets are ignored", func(t *testing.T) {
		wallets := walletsWith(3,
			wallet(100, now.Add(-2*time.Hour).Format(time.RFC3339)),
			wallet(50, "not-a-date"),
			wallet(50, at(15)),
		)
		if got, ok := walletValidToForBalance(wallets, 100, now, cstZone); ok {
			t.Fatalf("unexpected match %s from expired wallet", got.Format(time.RFC3339))
		}
		got, ok := walletValidToForBalance(wallets, 50, now, cstZone)
		if !ok || got.Format(time.RFC3339) != at(15) {
			t.Fatalf("matched = %v, %v; want %s", got.Format(time.RFC3339), ok, at(15))
		}
	})

	t.Run("unmatched target does not guess", func(t *testing.T) {
		wallets := walletsWith(1, wallet(75, at(15)))
		if _, ok := walletValidToForBalance(wallets, 42, now, cstZone); ok {
			t.Fatal("unexpected subset match")
		}
	})
}
