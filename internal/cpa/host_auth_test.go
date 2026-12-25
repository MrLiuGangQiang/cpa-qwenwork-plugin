package cpa

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginabi"
	"github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/pluginapi"
)

func hostCallbackResult(t *testing.T, result any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"ok": true, "result": result})
	if err != nil {
		t.Fatalf("marshal host result: %v", err)
	}
	return raw
}

func TestHostAuthListFiltersQwenWorkEntries(t *testing.T) {
	plugin := NewPlugin(func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostAuthList {
			t.Fatalf("unexpected host method %s", method)
		}
		return hostCallbackResult(t, map[string]any{"files": []pluginapi.HostAuthFileEntry{
			{AuthIndex: "idx-1", ID: "qwenwork-a", Name: "qwenwork-a.json", Provider: ProviderID, Type: ProviderID},
			{AuthIndex: "idx-2", ID: "other", Name: "other.json", Provider: "other"},
			{AuthIndex: "idx-3", ID: "qwenwork-b", Name: "renamed.json"},
		}}), nil
	})
	entries, err := plugin.hostQwenWorkEntries()
	if err != nil {
		t.Fatalf("list QwenWork entries: %v", err)
	}
	if len(entries) != 2 || entries[0].AuthIndex != "idx-1" || entries[1].AuthIndex != "idx-3" {
		t.Fatalf("filtered entries = %#v", entries)
	}
}

func TestHostAuthGetResolvesFileNameFallbacks(t *testing.T) {
	tests := []struct {
		name     string
		getName  string
		getPath  string
		listName string
		want     string
	}{
		{name: "payload name", getName: "qwenwork-payload.json", want: "qwenwork-payload.json"},
		{name: "payload path", getPath: `C:\oauth\qwenwork-path.json`, want: "qwenwork-path.json"},
		{name: "list fallback", listName: "qwenwork-list.json", want: "qwenwork-list.json"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plugin := NewPlugin(func(method string, payload []byte) ([]byte, error) {
				switch method {
				case pluginabi.MethodHostAuthGet:
					doc := json.RawMessage(`{"type":"qwenwork","provider":"qwenwork","token":"tok"}`)
					if test.name == "payload name" {
						doc = json.RawMessage(`"{\"type\":\"qwenwork\",\"provider\":\"qwenwork\",\"token\":\"tok\"}"`)
					}
					return hostCallbackResult(t, struct {
						AuthIndex string          `json:"auth_index"`
						Name      string          `json:"name"`
						Path      string          `json:"path"`
						JSON      json.RawMessage `json:"json"`
					}{AuthIndex: "idx-1", Name: test.getName, Path: test.getPath, JSON: doc}), nil
				case pluginabi.MethodHostAuthList:
					return hostCallbackResult(t, map[string]any{"files": []pluginapi.HostAuthFileEntry{{
						AuthIndex: "idx-1", Name: test.listName, Provider: ProviderID,
					}}}), nil
				default:
					t.Fatalf("unexpected host method %s", method)
					return nil, nil
				}
			})
			record, err := plugin.hostAuthGet("idx-1")
			if err != nil {
				t.Fatalf("hostAuthGet: %v", err)
			}
			if record.Name != test.want {
				t.Fatalf("resolved name = %q, want %q", record.Name, test.want)
			}
			if record.Doc.Token != "tok" {
				t.Fatalf("token = %q, want tok", record.Doc.Token)
			}
		})
	}
}

func TestCredentialFileNamesAreScopedAndSafe(t *testing.T) {
	valid := []string{"qwenwork.json", "qwenwork-a.json", "QwenWork-UID.JSON", "qwenwork-v2.0.json"}
	for _, name := range valid {
		if got, err := validateCredentialFileName(name); err != nil || got != name {
			t.Fatalf("validate %q = %q, %v", name, got, err)
		}
	}
	invalid := []string{"", "../qwenwork-a.json", `qwenwork\a.json`, "other.json", "qwenworkevil.json", "qwenwork-a.txt", "qwenwork-a?.json"}
	for _, name := range invalid {
		if _, err := validateCredentialFileName(name); err == nil {
			t.Fatalf("validate %q unexpectedly succeeded", name)
		}
	}
	if got := credentialBaseName(`C:\oauth\qwenwork-a.json`); got != "qwenwork-a.json" {
		t.Fatalf("Windows basename = %q", got)
	}
	if got := credentialBaseName("/oauth/qwenwork-b.json"); got != "qwenwork-b.json" {
		t.Fatalf("POSIX basename = %q", got)
	}
}

func TestImportCredentialFileName(t *testing.T) {
	if got := importCredentialFileName(credentialFile{AccountID: "qwenwork-abc"}); got != "qwenwork-abc.json" {
		t.Fatalf("account id filename = %q", got)
	}
	uidFile := importCredentialFileName(credentialFile{AccountID: "../bad", UID: "uid-1", Token: "tok"})
	if uidFile != ProviderID+"-"+shortHash("uid-1")+".json" {
		t.Fatalf("uid filename = %q", uidFile)
	}
	if got := importCredentialFileName(credentialFile{AuthKind: "local", AuthDir: `C:\QwenWork`}); got != "qwenwork-local.json" {
		t.Fatalf("local filename = %q", got)
	}
	if got := importCredentialFileName(credentialFile{Token: "token-value"}); got != "qwenwork-"+tokenSuffix("token-value")+".json" {
		t.Fatalf("token filename = %q", got)
	}
}

func TestCredentialIsQwenWork(t *testing.T) {
	if !credentialIsQwenWork(credentialFile{Type: ProviderID, Provider: ProviderID, OAuthProvider: ProviderID, Token: "tok"}) {
		t.Fatal("qwenwork credential was rejected")
	}
	if credentialIsQwenWork(credentialFile{Type: "other", Provider: ProviderID, Token: "tok"}) {
		t.Fatal("conflicting provider credential was accepted")
	}
	if !credentialIsQwenWork(credentialFile{AccountID: "qwenwork-legacy", Token: "tok"}) {
		t.Fatal("legacy qwenwork account id was rejected")
	}
	if !credentialIsQwenWork(credentialFile{Token: "minimal"}) {
		t.Fatal("minimal token credential was rejected")
	}
	if credentialIsQwenWork(credentialFile{}) {
		t.Fatal("empty credential was accepted")
	}
}

func TestPrepareTransferRecordsRedactsSecrets(t *testing.T) {
	text := `[
		{"type":"qwenwork","provider":"qwenwork","account_id":"qwenwork-ok","uid":"uid-ok","token":"secret-token","refresh_token":"secret-refresh","disabled":true},
		{"type":"other","token":"other-secret"},
		{"type":"qwenwork","auth_kind":"local","auth_dir":"C:\\Users\\private\\QwenWorkCN","uid":"uid-local"},
		{"type":"qwenwork"},
		"not-an-object"
	]`
	records, err := prepareTransferRecords(text, map[string]bool{"qwenwork-ok.json": true})
	if err != nil {
		t.Fatalf("prepare records: %v", err)
	}
	if len(records) != 5 {
		t.Fatalf("record count = %d, want 5", len(records))
	}
	if !records[0].Valid || !records[0].Exists || !records[0].HasToken || !records[0].HasRefreshToken || !records[0].Disabled {
		t.Fatalf("first record = %#v", records[0])
	}
	if records[1].Valid || !strings.Contains(records[1].Reason, "不是千问办公") {
		t.Fatalf("foreign record = %#v", records[1])
	}
	if !records[2].Valid || records[2].Kind != "local" {
		t.Fatalf("local record = %#v", records[2])
	}
	if records[3].Valid || records[4].Valid {
		t.Fatalf("invalid records unexpectedly marked valid: %#v", records)
	}
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatalf("marshal preview: %v", err)
	}
	preview := string(raw)
	for _, secret := range []string{"secret-token", "secret-refresh", "other-secret", "Users\\\\private"} {
		if strings.Contains(preview, secret) {
			t.Fatalf("preview leaked %q: %s", secret, preview)
		}
	}
	if !strings.Contains(preview, `"file_name":"qwenwork-ok.json"`) {
		t.Fatalf("preview missing safe file name: %s", preview)
	}
}

func TestHostAuthSaveValidatesFileNameAndPayload(t *testing.T) {
	calls := 0
	var savedName string
	var savedDoc map[string]any
	plugin := NewPlugin(func(method string, payload []byte) ([]byte, error) {
		calls++
		if method != pluginabi.MethodHostAuthSave {
			t.Fatalf("unexpected host method %s", method)
		}
		var req struct {
			Name string         `json:"name"`
			JSON map[string]any `json:"json"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode save request: %v", err)
		}
		savedName = req.Name
		savedDoc = req.JSON
		return hostCallbackResult(t, map[string]any{"name": req.Name, "path": "/oauth/" + req.Name}), nil
	})
	if err := plugin.hostAuthSave("../qwenwork-a.json", []byte(`{"type":"qwenwork","token":"t"}`)); err == nil {
		t.Fatal("unsafe file name was accepted")
	}
	if err := plugin.hostAuthSave("other.json", []byte(`{"type":"qwenwork","token":"t"}`)); err == nil {
		t.Fatal("foreign file name was accepted")
	}
	if err := plugin.hostAuthSave("qwenwork-a.json", []byte(`not-json`)); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	if calls != 0 {
		t.Fatalf("host.save calls = %d, want 0", calls)
	}
	if err := plugin.hostAuthSave("qwenwork-a.json", []byte(`{"type":"qwenwork","token":"t"}`)); err != nil {
		t.Fatalf("valid save failed: %v", err)
	}
	if calls != 1 || savedName != "qwenwork-a.json" || savedDoc["token"] != "t" {
		t.Fatalf("saved request = calls:%d name:%q doc:%#v", calls, savedName, savedDoc)
	}

	failing := NewPlugin(func(method string, payload []byte) ([]byte, error) {
		return []byte(`{"ok":false,"error":{"code":"save_failed","message":"disk full"}}`), nil
	})
	if err := failing.hostAuthSave("qwenwork-b.json", []byte(`{"type":"qwenwork","token":"t"}`)); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("host failure = %v, want disk full", err)
	}
}

func TestNormalizeAndMergeImportedCredential(t *testing.T) {
	raw := []byte(`{"token":"new-token","uid":"uid-1","display_name":"新账号"}`)
	normalized, err := normalizeImportedCredential(raw, "qwenwork-uid.json")
	if err != nil {
		t.Fatalf("normalize imported credential: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(normalized, &doc); err != nil {
		t.Fatalf("decode normalized credential: %v", err)
	}
	if doc["type"] != ProviderID || doc["provider"] != ProviderID || doc["oauth_provider"] != ProviderID || doc["auth_kind"] != "oauth" || doc["account_id"] != "qwenwork-uid" {
		t.Fatalf("normalized credential = %#v", doc)
	}

	existing := []byte(`{"type":"qwenwork","token":"old","refresh_token":"old-refresh","uid":"uid-old","disabled":true,"excluded_models":["flash"],"custom":"keep"}`)
	merged, err := mergeImportedCredential(existing, []byte(`{"type":"qwenwork","token":"new","refresh_token":"","display_name":"New"}`))
	if err != nil {
		t.Fatalf("merge imported credential: %v", err)
	}
	var mergedDoc map[string]any
	if err := json.Unmarshal(merged, &mergedDoc); err != nil {
		t.Fatalf("decode merged credential: %v", err)
	}
	if mergedDoc["token"] != "new" || mergedDoc["refresh_token"] != "old-refresh" || mergedDoc["uid"] != "uid-old" || mergedDoc["disabled"] != true || mergedDoc["custom"] != "keep" {
		t.Fatalf("merged credential = %#v", mergedDoc)
	}
	if !reflect.DeepEqual(mergedDoc["excluded_models"], []any{"flash"}) || mergedDoc["display_name"] != "New" {
		t.Fatalf("merged credential metadata = %#v", mergedDoc)
	}
	if updated, _ := mergedDoc["updated_at"].(string); strings.TrimSpace(updated) == "" {
		t.Fatalf("merged credential missing updated_at: %#v", mergedDoc)
	}
}

func TestHostAuthErrorsPropagate(t *testing.T) {
	plugin := NewPlugin(func(method string, payload []byte) ([]byte, error) {
		return nil, errors.New("host offline")
	})
	if _, err := plugin.hostAuthList(); err == nil || !strings.Contains(err.Error(), "host offline") {
		t.Fatalf("hostAuthList error = %v", err)
	}
}
