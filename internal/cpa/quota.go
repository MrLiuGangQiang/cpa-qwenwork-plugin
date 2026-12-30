package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

type accountContext struct {
	Data struct {
		Plan struct {
			Name            string  `json:"name"`
			IsPersonal      bool    `json:"is_personal_version"`
			NextRefreshDate *string `json:"next_refresh_date"`
			NextDueDate     *string `json:"next_due_date"`
		} `json:"plan"`
		Quota struct {
			Remaining *float64 `json:"remaining"`
			Total     *float64 `json:"total"`
			Used      *float64 `json:"used"`
			Exceeded  bool     `json:"exceeded"`
		} `json:"quota"`
	} `json:"data"`
}

type walletBalance struct {
	TotalBalance *float64 `json:"total_balance"`
}

type activeWallet struct {
	Balance *float64 `json:"balance"`
	ValidTo string   `json:"valid_to"`
}

type walletsResponse struct {
	Data struct {
		ActiveWallets struct {
			Wallets []activeWallet `json:"wallets"`
			Total   int            `json:"total"`
		} `json:"active_wallets"`
		DailyCredits    walletBalance `json:"daily_credits"`
		LongtermCredits walletBalance `json:"longterm_credits"`
		MonthlyCredits  walletBalance `json:"monthly_credits"`
	} `json:"data"`
}

type enterpriseQuotaPayload struct {
	NextUsedResetAt      string `json:"next_used_reset_at"`
	NextUsedResetAtCamel string `json:"nextUsedResetAt"`
}

type enterpriseQuotaResponse struct {
	Data *enterpriseQuotaPayload `json:"data"`
	enterpriseQuotaPayload
}

func (r enterpriseQuotaResponse) resetAt() string {
	raw := strings.TrimSpace(firstNonEmpty(r.NextUsedResetAt, r.NextUsedResetAtCamel))
	if r.Data != nil {
		raw = strings.TrimSpace(firstNonEmpty(r.Data.NextUsedResetAt, r.Data.NextUsedResetAtCamel, raw))
	}
	return raw
}

func fetchJSON(p *Plugin, cred *credential, url string, out any) error {
	return fetchJSONWithContext(p.ctx, cred, url, out)
}

func fetchJSONWithContext(ctx context.Context, cred *credential, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("authorization", "Bearer "+cred.token)
	req.Header.Set("accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errDeviceUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

func (u *credentialUse) quota(p *Plugin) (*credential, accountContext, walletsResponse, error) {
	cred, err := u.prepare(p, false)
	if err != nil {
		return nil, accountContext{}, walletsResponse{}, err
	}
	acct, wallets, err := fetchQuotaData(p, cred)
	if errors.Is(err, errDeviceUnauthorized) {
		cred, err = u.prepare(p, true)
		if err == nil {
			acct, wallets, err = fetchQuotaData(p, cred)
		}
	}
	return cred, acct, wallets, err
}

func fetchQuotaData(p *Plugin, cred *credential) (accountContext, walletsResponse, error) {
	var acct accountContext
	var wallets walletsResponse
	if err := fetchJSON(p, cred, cred.origin+"/api/v1/adapter/user/account-context?include=user,plan,quota", &acct); err != nil {
		return acct, wallets, fmt.Errorf("查询账户失败: %w", err)
	}
	if err := fetchJSON(p, cred, cred.origin+"/api/v1/adapter/user/wallets", &wallets); err != nil {
		return acct, walletsResponse{}, nil
	}
	return acct, wallets, nil
}

// fetchEnterpriseResetAt queries the enterprise quota settings endpoint for the
// next used-credit reset time. It is best-effort: failures return "".
func (p *Plugin) fetchEnterpriseResetAt(cred *credential) string {
	if p == nil || cred == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
	defer cancel()
	var out enterpriseQuotaResponse
	if err := fetchJSONWithContext(ctx, cred, cred.origin+"/api/v1/adapter/biz/settings/enterprise/quota", &out); err != nil {
		return ""
	}
	raw := out.resetAt()
	if raw == "" {
		return ""
	}
	t, ok := parseQuotaTime(raw, time.FixedZone("CST", 8*3600))
	if !ok || !t.After(time.Now()) {
		return ""
	}
	return t.Format(time.RFC3339)
}

func (p *Plugin) handleQuotaIdentifier() (any, error) {
	return rpcIdentifierResponse{Identifier: ProviderID, Identifiers: []string{ProviderID}, CredentialProviders: []string{ProviderID}}, nil
}

func (p *Plugin) handleQuotaDescribe() (any, error) {
	return pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{ProviderID},
		DisplayName:        "千问办公额度",
		SupportsReset:      false,
	}, nil
}

func (p *Plugin) handleQuotaFetch(raw []byte) (any, error) {
	var req pluginapi.QuotaFetchRequest
	if len(raw) > 0 && json.Unmarshal(raw, &req) != nil {
		return nil, errors.New("无法解析额度请求")
	}
	use := storedUse(req.AuthID, req.AuthIndex, req.StorageJSON, req.Metadata)
	cred, acct, wallets, err := use.quota(p)
	if err != nil {
		return nil, err
	}
	planName := acct.Data.Plan.Name
	if planName == "" {
		planName = "千问办公"
	}
	var groups []pluginapi.QuotaGroup
	if hasSharedAccountQuota(acct, wallets) {
		groups = sharedAccountQuotaGroups(acct, wallets, p.fetchEnterpriseResetAt(cred))
	} else {
		groups = quotaGroups(req.AuthID, acct, wallets)
	}
	p.accountCredits(req.AuthID, acct, wallets)
	var summary []pluginapi.QuotaMetric
	if len(groups) == 0 {
		summary = fallbackQuotaSummary(acct)
	}
	return pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{Plan: planName, TierName: planName},
		Summary:      summary,
		Groups:       groups,
	}, nil
}

func fallbackQuotaSummary(acct accountContext) []pluginapi.QuotaMetric {
	summary := make([]pluginapi.QuotaMetric, 0, 2)
	appendPoints := func(key, label string, balance *float64) {
		if balance == nil {
			return
		}
		summary = append(summary, pluginapi.QuotaMetric{
			Key: key, Label: label, Value: math.Round(*balance*100) / 100, Unit: "积分", Format: "number",
		})
	}
	appendPoints("remaining", "可用总额", acct.Data.Quota.Remaining)
	appendPoints("total", "总额度", acct.Data.Quota.Total)
	return summary
}

func parseQuotaTime(raw string, cstZone *time.Location) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if t, err := time.ParseInLocation("2006-01-02", s, cstZone); err == nil {
		return t, true
	}
	return time.Time{}, false
}

const walletBalanceTolerance = 0.01

type liveWallet struct {
	balance float64
	validTo time.Time
}

func liveWallets(wallets walletsResponse, now time.Time, cstZone *time.Location) []liveWallet {
	active := wallets.Data.ActiveWallets
	// active_wallets is paginated. Do not infer bucket expiry from a partial list.
	if active.Total > 0 && len(active.Wallets) < active.Total {
		return nil
	}
	live := make([]liveWallet, 0, len(active.Wallets))
	for _, w := range active.Wallets {
		if w.Balance == nil || math.IsNaN(*w.Balance) || math.IsInf(*w.Balance, 0) || *w.Balance <= 0 {
			continue
		}
		t, ok := parseQuotaTime(w.ValidTo, cstZone)
		if !ok || !t.After(now.Add(-time.Minute)) {
			continue
		}
		live = append(live, liveWallet{balance: *w.Balance, validTo: t})
	}
	return live
}

// walletValidToForBalance returns the earliest valid_to among active wallets
// whose balances add up to the requested bucket total. A bucket can combine
// multiple wallets (for example, a free monthly grant plus paid monthly
// credits), so exact single-wallet matches are tried first, then a bounded
// meet-in-the-middle subset search.
func walletValidToForBalance(wallets walletsResponse, balance float64, now time.Time, cstZone *time.Location) (time.Time, bool) {
	if balance <= 0 {
		return time.Time{}, false
	}
	entries := liveWallets(wallets, now, cstZone)
	if len(entries) == 0 {
		return time.Time{}, false
	}

	var single time.Time
	for _, w := range entries {
		if math.Abs(w.balance-balance) >= walletBalanceTolerance {
			continue
		}
		if single.IsZero() || w.validTo.Before(single) {
			single = w.validTo
		}
	}
	if !single.IsZero() {
		return single, true
	}
	return walletSubsetExpiry(entries, balance)
}

func walletSubsetExpiry(entries []liveWallet, target float64) (time.Time, bool) {
	if len(entries) == 0 || len(entries) > 24 {
		return time.Time{}, false
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].validTo.Before(entries[j].validTo)
	})

	type subset struct {
		sum      float64
		earliest int
	}
	enumerate := func(start, end int) []subset {
		result := make([]subset, 0, 1<<(end-start))
		result = append(result, subset{earliest: -1})
		for index := start; index < end; index++ {
			base := len(result)
			for i := 0; i < base; i++ {
				prev := result[i]
				earliest := index
				if prev.earliest >= 0 && prev.earliest < earliest {
					earliest = prev.earliest
				}
				result = append(result, subset{sum: prev.sum + entries[index].balance, earliest: earliest})
			}
		}
		return result
	}

	split := len(entries) / 2
	left := enumerate(0, split)
	right := enumerate(split, len(entries))
	sort.Slice(right, func(i, j int) bool {
		return right[i].sum < right[j].sum
	})

	low := target - walletBalanceTolerance
	high := target + walletBalanceTolerance
	best := len(entries)
	for _, l := range left {
		start := sort.Search(len(right), func(i int) bool {
			return right[i].sum >= low-l.sum
		})
		for i := start; i < len(right) && right[i].sum <= high-l.sum; i++ {
			r := right[i]
			if l.earliest < 0 && r.earliest < 0 {
				continue
			}
			earliest := l.earliest
			if earliest < 0 || (r.earliest >= 0 && r.earliest < earliest) {
				earliest = r.earliest
			}
			if earliest < best {
				best = earliest
			}
		}
	}
	if best == len(entries) {
		return time.Time{}, false
	}
	return entries[best].validTo, true
}

func resolveMonthlyResetTime(acct accountContext, wallets walletsResponse, now time.Time) string {
	cstZone := time.FixedZone("CST", 8*3600)
	nowCST := now.In(cstZone)
	monthlyBal := 0.0
	if wallets.Data.MonthlyCredits.TotalBalance != nil {
		monthlyBal = *wallets.Data.MonthlyCredits.TotalBalance
	}
	if matched, ok := walletValidToForBalance(wallets, monthlyBal, nowCST, cstZone); ok {
		return matched.Format(time.RFC3339)
	}
	for _, ptr := range []*string{acct.Data.Plan.NextRefreshDate, acct.Data.Plan.NextDueDate} {
		if ptr == nil {
			continue
		}
		if t, ok := parseQuotaTime(*ptr, cstZone); ok && t.After(nowCST.Add(-time.Minute)) {
			return t.Format(time.RFC3339)
		}
	}
	var earliest time.Time
	for _, w := range liveWallets(wallets, nowCST, cstZone) {
		if earliest.IsZero() || w.validTo.Before(earliest) {
			earliest = w.validTo
		}
	}
	if !earliest.IsZero() && earliest.Sub(nowCST) <= 45*24*time.Hour {
		return earliest.Format(time.RFC3339)
	}
	return time.Date(nowCST.Year(), nowCST.Month()+1, 1, 0, 0, 0, 0, cstZone).Format(time.RFC3339)
}

// personalBucketResetTimes derives the daily and long-term bucket expiry times
// from the active wallet details. An empty string means the time is unknown.
func personalBucketResetTimes(wallets walletsResponse, now time.Time) (daily, longterm string) {
	cstZone := time.FixedZone("CST", 8*3600)
	nowCST := now.In(cstZone)
	if balance := wallets.Data.DailyCredits.TotalBalance; balance != nil && *balance > 0 {
		expires := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day()+1, 0, 0, 0, 0, cstZone)
		if matched, ok := walletValidToForBalance(wallets, *balance, nowCST, cstZone); ok {
			expires = matched
		}
		daily = expires.Format(time.RFC3339)
	}
	if balance := wallets.Data.LongtermCredits.TotalBalance; balance != nil && *balance > 0 {
		if matched, ok := walletValidToForBalance(wallets, *balance, nowCST, cstZone); ok {
			longterm = matched.Format(time.RFC3339)
		}
	}
	return daily, longterm
}

func walletRemaining(authID string, wallets walletsResponse) (monthly, other *float64) {
	monthlyBalance := wallets.Data.MonthlyCredits.TotalBalance
	otherBalance := wallets.Data.LongtermCredits.TotalBalance
	if monthlyBalance == nil || otherBalance == nil {
		return nil, nil
	}
	baseline := loadBaseline()
	monthlyPeak := peakOf(baseline, authID+":月度", *monthlyBalance)
	otherPeak := peakOf(baseline, authID+":长期", *otherBalance)
	monthlyValue := fraction(*monthlyBalance, monthlyPeak)
	otherValue := fraction(*otherBalance, otherPeak)
	raw, _ := json.MarshalIndent(baseline, "", "  ")
	_ = os.WriteFile(baselinePath(), raw, 0o644)
	return &monthlyValue, &otherValue
}

func hasPositiveWalletBalance(balance walletBalance) bool {
	return balance.TotalBalance != nil && *balance.TotalBalance > 0
}

// Enterprise/team accounts can expose a shared quota pool in account-context
// while their personal wallet balances remain at zero.
func hasSharedAccountQuota(acct accountContext, wallets walletsResponse) bool {
	quota := acct.Data.Quota
	if quota.Total == nil || *quota.Total <= 0 || quota.Remaining == nil {
		return false
	}
	balances := wallets.Data
	return !hasPositiveWalletBalance(balances.DailyCredits) &&
		!hasPositiveWalletBalance(balances.MonthlyCredits) &&
		!hasPositiveWalletBalance(balances.LongtermCredits)
}

func sharedAccountQuotaGroups(acct accountContext, wallets walletsResponse, resetTime string) []pluginapi.QuotaGroup {
	remaining := math.Max(0, *acct.Data.Quota.Remaining)
	total := *acct.Data.Quota.Total
	remainingFraction := fraction(remaining, total)
	if acct.Data.Quota.Exceeded {
		remainingFraction = 0
	}
	description := fmt.Sprintf("企业共享余额 %.2f 积分 · 总额 %.2f", remaining, total)
	if used := acct.Data.Quota.Used; used != nil {
		description = fmt.Sprintf("企业共享余额 %.2f 积分 · 总额 %.2f · 个人已用 %.2f", remaining, total, *used)
	}
	if strings.TrimSpace(resetTime) == "" {
		resetTime = resolveMonthlyResetTime(acct, wallets, time.Now())
	}
	return []pluginapi.QuotaGroup{{Buckets: []pluginapi.QuotaBucket{{
		Window:            "月度订阅积分",
		RemainingFraction: remainingFraction,
		ResetTime:         resetTime,
		Description:       description,
	}}}}
}

// Serialise read/modify/write of the shared wallet baseline across concurrent accounts.
var baselineMu sync.Mutex

func quotaGroups(authID string, acct accountContext, wallets walletsResponse) []pluginapi.QuotaGroup {
	baselineMu.Lock()
	defer baselineMu.Unlock()
	monthlyRemaining, otherRemaining := walletRemaining(authID, wallets)
	if monthlyRemaining == nil || otherRemaining == nil {
		return nil
	}
	cstZone := time.FixedZone("CST", 8*3600)
	now := time.Now().In(cstZone)
	dailyReset, longtermReset := personalBucketResetTimes(wallets, now)
	var buckets []pluginapi.QuotaBucket

	if dailyBalance := wallets.Data.DailyCredits.TotalBalance; dailyBalance != nil && *dailyBalance > 0 {
		baseline := loadBaseline()
		dailyPeak := peakOf(baseline, authID+":每日", *dailyBalance)
		dailyValue := fraction(*dailyBalance, dailyPeak)
		raw, _ := json.MarshalIndent(baseline, "", "  ")
		_ = os.WriteFile(baselinePath(), raw, 0o644)
		buckets = append(buckets, pluginapi.QuotaBucket{
			Window:            "每日积分",
			RemainingFraction: dailyValue,
			ResetTime:         dailyReset,
			Description:       fmt.Sprintf("余额 %.2f 积分 · 剩余约 %.0f%%", *dailyBalance, dailyValue*100),
		})
	}

	monthlyBalance := wallets.Data.MonthlyCredits.TotalBalance
	buckets = append(buckets, pluginapi.QuotaBucket{
		Window:            "月度订阅积分",
		RemainingFraction: *monthlyRemaining,
		ResetTime:         resolveMonthlyResetTime(acct, wallets, now),
		Description:       fmt.Sprintf("余额 %.2f 积分 · 剩余约 %.0f%%", *monthlyBalance, *monthlyRemaining*100),
	})

	otherBalance := wallets.Data.LongtermCredits.TotalBalance
	if *otherBalance > 0 {
		buckets = append(buckets, pluginapi.QuotaBucket{
			Window:            "其他积分",
			RemainingFraction: *otherRemaining,
			ResetTime:         longtermReset,
			Description:       fmt.Sprintf("余额 %.2f 积分 · 剩余约 %.0f%%", *otherBalance, *otherRemaining*100),
		})
	}

	// 置空 DisplayName 并移除与桶重复的 Summary，启用客户端标准月度固定窗口三栏面板
	return []pluginapi.QuotaGroup{{Buckets: buckets}}
}

type baselineFile struct {
	Peaks map[string]float64 `json:"peaks"`
}

func baselinePath() string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	dir = filepath.Join(dir, "cpa-plugin-qwenwork")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, "quota-baseline.json")
}

func loadBaseline() baselineFile {
	baseline := baselineFile{Peaks: map[string]float64{}}
	if raw, err := os.ReadFile(baselinePath()); err == nil {
		_ = json.Unmarshal(raw, &baseline)
	}
	if baseline.Peaks == nil {
		baseline.Peaks = map[string]float64{}
	}
	return baseline
}

func peakOf(baseline baselineFile, key string, value float64) float64 {
	peak := baseline.Peaks[key]
	if value > peak {
		peak = value
	}
	baseline.Peaks[key] = peak
	return peak
}

func fraction(value, peak float64) float64 {
	if peak <= 0 {
		return 0
	}
	remaining := value / peak
	if remaining < 0 {
		remaining = 0
	}
	if remaining > 1 {
		remaining = 1
	}
	return math.Round(remaining*10000) / 10000
}
