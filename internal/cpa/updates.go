package cpa

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

const releaseEndpoint = "https://api.github.com/repos/MrLiuGangQiang/cpa-qwenwork-plugin/releases/latest"

type releaseInfo struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Available bool      `json:"available"`
	Notes     string    `json:"notes"`
	Checked   time.Time `json:"checked_at"`
}

type releaseCache struct {
	mu          sync.Mutex
	last        releaseInfo
	lastAttempt time.Time
	failed      bool
}

func parseVersion(tag string) ([3]int, bool) {
	var v [3]int
	parts := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (p *Plugin) checkUpdate(force bool) pluginapi.ManagementResponse {
	cache := &p.updates
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := time.Now()
	if !force && !cache.last.Checked.IsZero() && now.Sub(cache.last.Checked) < 6*time.Hour {
		return managementJSONResponse(200, cache.last)
	}
	if now.Sub(cache.lastAttempt) < 10*time.Second {
		if cache.failed {
			return managementErrorResponse(503, "请稍后再试")
		}
		return managementJSONResponse(200, cache.last)
	}
	cache.lastAttempt, cache.failed = now, true
	ctx, cancel := context.WithTimeout(p.ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseEndpoint, nil)
	if err != nil {
		return managementErrorResponse(500, "无法创建更新请求")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	// New request, not a copy of the incoming management request.
	resp, err := httpClient.Do(req)
	if err != nil {
		return managementErrorResponse(502, "无法连接 GitHub，请检查 CPA 的网络连接")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return managementErrorResponse(502, "GitHub 返回 HTTP "+strconv.Itoa(resp.StatusCode))
	}
	var data struct {
		Tag        string `json:"tag_name"`
		Body       string `json:"body"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data)
	current, ok1 := parseVersion(Version)
	latest, ok2 := parseVersion(data.Tag)
	if err != nil || data.Draft || data.Prerelease || !ok1 || !ok2 {
		return managementErrorResponse(502, "无法识别正式发布版本")
	}
	available := false
	for i, n := range latest {
		if n != current[i] {
			available = n > current[i]
			break
		}
	}
	cache.last = releaseInfo{Version, data.Tag, available, truncate(data.Body, 8192), now}
	cache.failed = false
	return managementJSONResponse(200, cache.last)
}
