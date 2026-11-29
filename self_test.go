package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelTransport(t *testing.T) {
	for _, tc := range []struct {
		name, model, key string
	}{{"local-no-key", "qwen-test", ""}, {"local-with-key", "qwen-test", "local-test-key"}} {
		t.Run(tc.name, func(t *testing.T) {
			var received M
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.key != "" && r.Header.Get("Authorization") != "Bearer "+tc.key {
					t.Error("missing provider key")
				}
				if tc.key == "" && r.Header.Get("Authorization") != "" {
					t.Error("unexpected authorization header")
				}
				if json.NewDecoder(r.Body).Decode(&received) != nil {
					t.Error("bad request")
				}
				write(w, 200, M{"choices": []M{{"message": M{"content": "测试响应"}}}})
			}))
			defer upstream.Close()
			c := M{"url": upstream.URL, "key": tc.key, "model": tc.model}
			text, e := callAI(c, "系统提示", M{"subject": "英语"})
			if e != nil || text != "测试响应" || str(received["model"]) != tc.model || len(arr(received["messages"])) != 2 {
				t.Fatal("AI transport", e)
			}
		})
	}
}

func setupAIConfigTest(t *testing.T) {
	oldState, oldFile, oldKey := aiState, aiFile, key
	aiState = newAISettings()
	aiFile = filepath.Join(t.TempDir(), "ai-config.json")
	key = "test-teacher-key"
	t.Cleanup(func() { aiState, aiFile, key = oldState, oldFile, oldKey })
}

func callAIConfigAPI(t *testing.T, method, body string) (int, string, M) {
	t.Helper()
	r := httptest.NewRequest(method, "/api/ai/config", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:23456"
	r.Header.Set("X-Teacher-Key", key)
	w := httptest.NewRecorder()
	handler(w, r)
	raw := w.Body.String()
	var x M
	if json.Unmarshal(w.Body.Bytes(), &x) != nil {
		t.Fatalf("invalid API response: %s", raw)
	}
	return w.Code, raw, x
}

func TestAIConfigPersistenceAndRedaction(t *testing.T) {
	setupAIConfigTest(t)
	n, raw, x := callAIConfigAPI(t, "POST", `{"action":"save","provider":"local","url":"http://127.0.0.1:11434/v1/chat/completions","model":"qwen-test","visionModel":"qwen-vision-test","key":"local-secret"}`)
	if n != 200 || strings.Contains(raw, "local-secret") {
		t.Fatal("save or redaction failed", n, raw)
	}
	if !yes(obj(obj(obj(x["state"])["providers"])["local"])["hasKey"]) {
		t.Fatal("missing saved-key status")
	}
	if got := str(visionAIConfig()["model"]); got != "qwen-vision-test" {
		t.Fatal("independent vision route", got)
	}
	n, _, _ = callAIConfigAPI(t, "POST", `{"action":"save","provider":"local","url":"http://127.0.0.1:11434/v1/chat/completions","model":"qwen-test","key":""}`)
	if n != 200 || aiState.Providers[providerLocal].Key != "local-secret" {
		t.Fatal("blank key did not preserve saved key", n)
	}
	n, _, _ = callAIConfigAPI(t, "POST", `{"action":"activate","provider":"local"}`)
	if n != 200 {
		t.Fatal("activate", n)
	}
	aiState = nil
	if e := loadAISettings(); e != nil {
		t.Fatal(e)
	}
	if aiState.Active != providerLocal || str(textAIConfig()["key"]) != "local-secret" {
		t.Fatal("restart did not restore the provider")
	}
	n, raw, _ = callAIConfigAPI(t, "GET", "")
	if n != 200 || strings.Contains(raw, "local-secret") {
		t.Fatal("GET leaked credentials", n, raw)
	}
	n, _, _ = callAIConfigAPI(t, "POST", `{"action":"disable"}`)
	if n != 200 || textAIConfig() != nil || visionAIConfig() != nil {
		t.Fatal("disable did not block AI routes", n)
	}
	n, _, _ = callAIConfigAPI(t, "POST", `{"action":"clear","provider":"local"}`)
	if n != 200 || aiState.Providers[providerLocal].Key != "" {
		t.Fatal("clear did not reset the configuration", n)
	}
	n, _, _ = callAIConfigAPI(t, "POST", `{"action":"save","provider":"local","url":"http://127.0.0.1:11434/v1/chat/completions","model":"qwen-test","key":"local-secret"}`)
	if n != 200 {
		t.Fatal("resave", n)
	}
	if e := os.Rename(aiFile, aiFile+".bak"); e != nil {
		t.Fatal(e)
	}
	aiState = nil
	if e := loadAISettings(); e != nil || str(textAIConfig()["key"]) != "local-secret" {
		t.Fatal("interrupted-write backup was not restored", e)
	}
}

func TestSupportedProvidersAreKept(t *testing.T) {
	setupAIConfigTest(t)
	legacy := `{"enabled":true,"active":"deepseek","providers":{"openai":{"url":"https://api.openai.com/v1/chat/completions","model":"gpt-test","key":"x"},"doubao":{"url":"https://ark.cn-beijing.volces.com/api/v3/chat/completions","model":"doubao-test","key":"x"},"deepseek":{"url":"https://api.deepseek.com/chat/completions","model":"deepseek-chat","key":"legacy-secret"},"local":{"url":"http://127.0.0.1:11434/v1/chat/completions","model":"qwen-test","key":""}}}`
	if e := os.WriteFile(aiFile, []byte(legacy), 0600); e != nil {
		t.Fatal(e)
	}
	if e := loadAISettings(); e != nil {
		t.Fatal(e)
	}
	if aiState.Active != providerDeepseek || len(aiState.Providers) != 2 || aiState.Providers[providerDeepseek] == nil || aiState.Providers[providerLocal] == nil {
		t.Fatal("supported providers were not preserved", aiState)
	}
	for _, name := range []string{"openai", "doubao"} {
		if _, ok := aiState.Providers[name]; ok {
			t.Fatal(name + " should be dropped")
		}
	}
	if str(textAIConfig()["key"]) != "legacy-secret" {
		t.Fatal("active provider key was lost")
	}
}

func TestCatalogLoaded(t *testing.T) {
	if len(catalogItems) < 200 {
		t.Fatalf("catalog too small: %d", len(catalogItems))
	}
	if len(catalogStages) != 4 {
		t.Fatalf("stages = %v", catalogStages)
	}
	hasHighMath := false
	for _, it := range catalogItems {
		if it.Name == "" || it.Subject == "" || it.Stage == "" {
			t.Fatalf("catalog item missing fields: %+v", it)
		}
		if it.Stage == "高中" && it.Subject == "数学" {
			hasHighMath = true
		}
	}
	if !hasHighMath || len(catalogSubjects) < 10 {
		t.Fatal("catalog content looks incomplete")
	}
}

func TestTOCAlignment(t *testing.T) {
	materials := "第一章 函数与极限 ...... 1\n第二章 导数与微分 ...... 25\n第三章 微分中值定理 ...... 60"
	raw := `{"summary":"数学课程","units":[{"title":"中值定理","goal":"理解罗尔定理","chapter":3},{"title":"函数","goal":"掌握函数概念","chapter":1},{"title":"导数","goal":"会求导","chapter":2}]}`
	out, ok := alignUnitsToTOC(materials, raw, 45)
	if !ok {
		t.Fatal("alignment was not applied")
	}
	var doc struct {
		Summary string `json:"summary"`
		Units   []struct {
			Title   string  `json:"title"`
			Goal    string  `json:"goal"`
			Minutes float64 `json:"minutes"`
			Basis   string  `json:"basis"`
		} `json:"units"`
	}
	if e := json.Unmarshal([]byte(out), &doc); e != nil {
		t.Fatal(e)
	}
	want := []string{"函数与极限", "导数与微分", "微分中值定理"}
	if len(doc.Units) != len(want) {
		t.Fatalf("unit count %d", len(doc.Units))
	}
	for i, w := range want {
		u := doc.Units[i]
		if u.Title != w || u.Minutes != 45 || u.Basis != "教材目录" || u.Goal == "" {
			t.Fatalf("unit %d = %+v", i, u)
		}
	}
	if doc.Units[0].Goal != "掌握函数概念" || doc.Units[2].Goal != "理解罗尔定理" {
		t.Fatal("chapter goals were not mapped in book order")
	}
}

func TestTOCAlignmentRequiresRealTOC(t *testing.T) {
	if _, ok := alignUnitsToTOC("随便一段笔记", `{"summary":"x","units":[{"goal":"a"}]}`, 30); ok {
		t.Fatal("short material must not be treated as a TOC")
	}
	cases := map[string]string{
		"第1章 绪论 12":        "绪论",
		"1.1 集合":           "集合",
		"Chapter 3 Limits": "Limits",
	}
	for in, want := range cases {
		if got := cleanTOCLine(in); got != want {
			t.Errorf("cleanTOCLine(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestAIConfigCorruptionIsPreserved(t *testing.T) {
	setupAIConfigTest(t)
	damaged := []byte("{not-valid-json")
	if e := os.WriteFile(aiFile, damaged, 0600); e != nil {
		t.Fatal(e)
	}
	if e := loadAISettings(); e == nil || aiState.Enabled {
		t.Fatal("damaged configuration was not disabled", e)
	}
	got, e := os.ReadFile(aiFile)
	if e != nil || string(got) != string(damaged) {
		t.Fatal("damaged configuration was overwritten")
	}
}

func TestVisionTestRequiresVisionModel(t *testing.T) {
	setupAIConfigTest(t)
	if status, e := runAIConnectionTest(providerLocal, "vision"); status != 400 || e == nil {
		t.Fatal("text-only local configuration was accepted for vision", status, e)
	}
}

func TestAtomicWriteFailurePreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte("original")
	if e := os.WriteFile(path, original, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(path+".bak", 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(path+".bak", "occupied"), []byte("x"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := writeJSONAtomic(path, M{"new": true}); e == nil {
		t.Fatal("expected atomic write failure")
	}
	got, e := os.ReadFile(path)
	if e != nil || string(got) != string(original) {
		t.Fatal("original file was lost after failed write")
	}
}
func TestNormalizeSystemProxy(t *testing.T) {
	for input, want := range map[string]string{
		"http://127.0.0.1:65532":                   "http://127.0.0.1:65532",
		"127.0.0.1:8080":                           "http://127.0.0.1:8080",
		"http=127.0.0.1:8080;https=127.0.0.1:8443": "http://127.0.0.1:8443",
		"": "",
	} {
		if got := normalizeSystemProxy(input); got != want {
			t.Errorf("normalizeSystemProxy(%q)=%q, want %q", input, got, want)
		}
	}
}

func TestArchivePersistence(t *testing.T) {
	old := file
	defer func() { file = old }()
	file = filepath.Join(t.TempDir(), "classroom-data.json")
	call := func(s string) (int, M) {
		r := httptest.NewRequest("POST", "/api/study-archive", strings.NewReader(s))
		w := httptest.NewRecorder()
		archiveAPI(w, r)
		var x M
		json.Unmarshal(w.Body.Bytes(), &x)
		return w.Code, x
	}
	n, x := call(`{"action":"create","books":[{"id":"a","title":"English"}]}`)
	if n != 200 {
		t.Fatal(n, x)
	}
	secret := str(x["secret"])
	n, x = call(`{"action":"load","secret":"` + secret + `"}`)
	if n != 200 || len(arr(x["books"])) != 1 {
		t.Fatal(n, x)
	}
	n, x = call(`{"action":"save","secret":"` + secret + `","revision":1,"books":[{"id":"b","title":"Math"}]}`)
	if n != 200 || num(x["revision"]) != 2 {
		t.Fatal(n, x)
	}
	n, x = call(`{"action":"save","secret":"` + secret + `","revision":1,"books":[]}`)
	if n != 409 {
		t.Fatal(n, x)
	}
	if a, e := os.ReadDir(filepath.Join(filepath.Dir(file), "study-archives")); e != nil || len(a) != 1 {
		t.Fatal(a, e)
	}
}
