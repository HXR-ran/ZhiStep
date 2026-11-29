package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed isbn.js
var isbnScript []byte

//go:embed qrcode.js
var qrScript []byte

//go:embed teacher.html
var teacher []byte

//go:embed student.html
var student []byte

//go:embed seed.json
var seed []byte

type M = map[string]any

var mu sync.Mutex
var db M
var rev int = 1
var key string
var file string
var urls []string
var aiFile string
var aiState *aiSettings

const (
	providerLocal    = "local"
	providerDeepseek = "deepseek"
)

type aiProviderSettings struct {
	URL             string `json:"url"`
	Model           string `json:"model"`
	Key             string `json:"key"`
	VisionModel     string `json:"visionModel,omitempty"`
	TestedAt        string `json:"testedAt,omitempty"`
	TestOK          bool   `json:"testOK,omitempty"`
	TestError       string `json:"testError,omitempty"`
	VisionTestedAt  string `json:"visionTestedAt,omitempty"`
	VisionTestOK    bool   `json:"visionTestOK,omitempty"`
	VisionTestError string `json:"visionTestError,omitempty"`
}

type aiSettings struct {
	Enabled   bool                           `json:"enabled"`
	Active    string                         `json:"active"`
	Providers map[string]*aiProviderSettings `json:"providers"`
}

func token() string {
	b := make([]byte, 24)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func str(x any) string { v, _ := x.(string); return v }
func obj(x any) M      { v, _ := x.(map[string]any); return v }
func arr(x any) []any  { v, _ := x.([]any); return v }
func num(x any) int {
	switch v := x.(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}
func yes(x any) bool { v, _ := x.(bool); return v }
func tm() string     { return time.Now().UTC().Format(time.RFC3339Nano) }
func find(a []any, k, v string) M {
	for _, x := range a {
		m := obj(x)
		if str(m[k]) == v {
			return m
		}
	}
	return nil
}
func clone(x any) any { b, _ := json.Marshal(x); var v any; json.Unmarshal(b, &v); return v }
func write(w http.ResponseWriter, n int, x any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(n)
	json.NewEncoder(w).Encode(x)
}
func fail(w http.ResponseWriter, n int, s string) { write(w, n, M{"error": s}) }
func read(w http.ResponseWriter, r *http.Request) (M, bool) {
	var x M
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	if e := json.NewDecoder(r.Body).Decode(&x); e != nil || x == nil {
		fail(w, 400, "请求格式无效")
		return nil, false
	}
	return x, true
}
func local(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
func auth(r *http.Request) bool {
	return local(r) && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Teacher-Key")), []byte(key)) == 1
}
func writeJSONAtomic(path string, value any) error {
	b, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	dir := filepath.Dir(path)
	tmpFile, e := os.CreateTemp(dir, ".zhijie-data-*.tmp")
	if e != nil {
		return e
	}
	tmp := tmpFile.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if e = tmpFile.Chmod(0600); e == nil {
		_, e = tmpFile.Write(b)
	}
	if e == nil {
		e = tmpFile.Sync()
	}
	closeErr := tmpFile.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}

	// Windows does not consistently replace an existing destination with Rename.
	// Move the previous file aside first, then roll it back if the new file cannot be installed.
	bak := path + ".bak"
	if _, statErr := os.Stat(path); statErr == nil {
		_ = os.Remove(bak)
		if e = os.Rename(path, bak); e != nil {
			return fmt.Errorf("无法备份旧数据文件：%w", e)
		}
		if e = os.Rename(tmp, path); e != nil {
			_ = os.Rename(bak, path)
			return fmt.Errorf("无法替换数据文件，已尝试恢复旧文件：%w", e)
		}
		_ = os.Remove(bak)
	} else if os.IsNotExist(statErr) {
		if e = os.Rename(tmp, path); e != nil {
			return e
		}
	} else {
		return statErr
	}
	ok = true
	return nil
}

func persist(next M) error {
	return writeJSONAtomic(file, next)
}

func restoreInterruptedWritePath(path string) bool {
	bak := path + ".bak"
	if _, e := os.Stat(path); os.IsNotExist(e) {
		if _, be := os.Stat(bak); be == nil {
			return os.Rename(bak, path) == nil
		}
	} else {
		_ = os.Remove(bak)
	}
	return false
}

func restoreInterruptedWrite() {
	if restoreInterruptedWritePath(file) {
		fmt.Println("Recovered previous classroom data from .bak")
	}
}

func aiProviderDefaults(name string) *aiProviderSettings {
	switch name {
	case providerDeepseek:
		return &aiProviderSettings{URL: "https://api.deepseek.com/chat/completions", Model: "deepseek-chat"}
	default:
		return &aiProviderSettings{URL: "http://127.0.0.1:11434/v1/chat/completions", Model: "qwen2.5:7b"}
	}
}

func newAISettings() *aiSettings {
	return &aiSettings{Active: providerLocal, Providers: map[string]*aiProviderSettings{
		providerLocal:    aiProviderDefaults(providerLocal),
		providerDeepseek: aiProviderDefaults(providerDeepseek),
	}}
}

func aiProviderNames() []string {
	return []string{providerLocal, providerDeepseek}
}

func validAIProvider(name string) bool {
	return name == providerLocal || name == providerDeepseek
}

func cloneAISettings(s *aiSettings) *aiSettings {
	if s == nil {
		return newAISettings()
	}
	b, _ := json.Marshal(s)
	var next aiSettings
	if json.Unmarshal(b, &next) != nil || next.Providers == nil {
		return newAISettings()
	}
	if !validAIProvider(next.Active) {
		next.Active = providerLocal
	}
	for _, name := range aiProviderNames() {
		if next.Providers[name] == nil {
			next.Providers[name] = aiProviderDefaults(name)
		}
	}
	return &next
}

func isLoopbackHost(u *url.URL) bool {
	h := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateAIEndpoint(raw string) error {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("请填写不含凭据或查询参数的接口地址")
	}
	if u.Scheme == "https" {
		return nil
	}
	// Plain HTTP is accepted only for a model running on this machine.
	if u.Scheme == "http" && isLoopbackHost(u) {
		return nil
	}
	return fmt.Errorf("远程接口必须使用 HTTPS；仅本机模型允许 http://")
}

func providerTextConfig(p *aiProviderSettings) M {
	if p == nil || p.URL == "" || p.Model == "" {
		return nil
	}
	if p.Key == "" && !strings.Contains(p.URL, "127.0.0.1") && !strings.Contains(p.URL, "localhost") {
		return nil
	}
	return M{"url": p.URL, "model": p.Model, "key": p.Key}
}

func providerVisionConfig(p *aiProviderSettings) M {
	if p == nil || p.URL == "" || p.VisionModel == "" {
		return nil
	}
	if p.Key == "" && !strings.Contains(p.URL, "127.0.0.1") && !strings.Contains(p.URL, "localhost") {
		return nil
	}
	return M{"url": p.URL, "model": p.VisionModel, "key": p.Key}
}

func activeTextAIConfigLocked() M {
	if aiState == nil || !aiState.Enabled || !validAIProvider(aiState.Active) {
		return nil
	}
	return providerTextConfig(aiState.Providers[aiState.Active])
}

func textAIConfig() M {
	mu.Lock()
	defer mu.Unlock()
	return activeTextAIConfigLocked()
}

func visionAIConfig() M {
	mu.Lock()
	defer mu.Unlock()
	if aiState == nil || !aiState.Enabled {
		return nil
	}
	return providerVisionConfig(aiState.Providers[providerLocal])
}

func publicAISettingsLocked() M {
	s := aiState
	if s == nil {
		s = newAISettings()
	}
	providers := M{}
	for _, name := range aiProviderNames() {
		p := s.Providers[name]
		if p == nil {
			p = aiProviderDefaults(name)
		}
		providers[name] = M{
			"url": p.URL, "model": p.Model, "visionModel": p.VisionModel,
			"hasKey": p.Key != "", "hasText": providerTextConfig(p) != nil, "hasVision": providerVisionConfig(p) != nil,
			"testedAt": p.TestedAt, "testOK": p.TestOK, "testError": p.TestError,
			"visionTestedAt": p.VisionTestedAt, "visionTestOK": p.VisionTestOK, "visionTestError": p.VisionTestError,
		}
	}
	return M{"enabled": s.Enabled, "active": s.Active, "providers": providers}
}

func validateAISettings(s *aiSettings) error {
	if s == nil || !validAIProvider(s.Active) || s.Providers == nil {
		return fmt.Errorf("配置结构无效")
	}
	for name, p := range s.Providers {
		if !validAIProvider(name) || p == nil || validateAIEndpoint(p.URL) != nil {
			return fmt.Errorf("平台配置无效")
		}
		if p.Key != "" && p.Model == "" {
			return fmt.Errorf("已保存密钥但缺少文本模型")
		}
		if name == providerLocal && p.Model == "" {
			return fmt.Errorf("本地模型缺少模型名称")
		}
	}
	if s.Enabled && providerTextConfig(s.Providers[s.Active]) == nil {
		return fmt.Errorf("活动平台的接口、模型或密钥不完整")
	}
	return nil
}

func loadAISettings() error {
	aiState = newAISettings()
	restoreInterruptedWritePath(aiFile)
	b, e := os.ReadFile(aiFile)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return fmt.Errorf("AI 配置读取失败，本次保持禁用：%w", e)
	}
	var next aiSettings
	if json.Unmarshal(b, &next) != nil {
		return fmt.Errorf("AI 配置无效，本次保持禁用；原文件未修改")
	}
	// Keep the supported providers and fill in defaults for any missing one.
	for name := range next.Providers {
		if !validAIProvider(name) {
			delete(next.Providers, name)
		}
	}
	if next.Providers == nil {
		next.Providers = map[string]*aiProviderSettings{}
	}
	for _, name := range aiProviderNames() {
		if next.Providers[name] == nil {
			next.Providers[name] = aiProviderDefaults(name)
		}
	}
	if !validAIProvider(next.Active) {
		next.Active = providerLocal
	}
	if validateAISettings(&next) != nil {
		return fmt.Errorf("AI 配置无效，本次保持禁用；原文件未修改")
	}
	aiState = &next
	return nil
}

func storeAISettingsLocked(next *aiSettings) error {
	if e := validateAISettings(next); e != nil {
		return e
	}
	if e := writeJSONAtomic(aiFile, next); e != nil {
		return e
	}
	aiState = next
	return nil
}

func newRoomCode(used map[string]bool) string {
	for i := int64(0); i < 1000; i++ {
		n := (time.Now().UnixNano()/1000 + i*7919) % 900000
		if n < 0 {
			n = -n
		}
		code := fmt.Sprintf("%06d", 100000+n)
		if !used[code] {
			used[code] = true
			return code
		}
	}
	return fmt.Sprintf("%06d", time.Now().UnixNano()%900000+100000)
}

func normalizeQuestion(raw any) M {
	q := obj(raw)
	if q == nil {
		return nil
	}
	if str(q["id"]) == "" {
		q["id"] = "migrated-" + token()[:12]
	}
	if str(q["title"]) == "" {
		q["title"] = "未命名题目"
	}
	if str(q["topic"]) == "" {
		q["topic"] = "待分类"
	}
	if str(q["kind"]) == "" {
		q["kind"] = "诊断"
	}
	if str(q["subject"]) == "" {
		q["subject"] = "数学"
	}
	if q["reviewed"] == nil {
		q["reviewed"] = false
	}
	if !validQ(q) {
		return nil
	}
	return q
}

// migrateData keeps user records intact while filling fields introduced by later builds.
// Invalid question content is not guessed: invalid bank items are skipped and affected rooms are returned to draft.
func migrateData(d M) (M, bool) {
	changed := false
	if d == nil {
		return nil, false
	}
	if num(d["version"]) != 3 {
		d["version"] = 3
		changed = true
	}
	if arr(d["rooms"]) == nil {
		d["rooms"] = []any{}
		changed = true
	}
	if arr(d["materials"]) == nil {
		d["materials"] = []any{}
		changed = true
	}
	if arr(d["bank"]) == nil {
		d["bank"] = []any{}
		changed = true
	}

	bank := make([]any, 0, len(arr(d["bank"])))
	for _, raw := range arr(d["bank"]) {
		q := normalizeQuestion(raw)
		if q != nil {
			bank = append(bank, q)
		} else {
			changed = true
		}
	}
	d["bank"] = bank

	materials := make([]any, 0, len(arr(d["materials"])))
	for i, raw := range arr(d["materials"]) {
		m := obj(raw)
		if m == nil {
			changed = true
			continue
		}
		if str(m["id"]) == "" {
			m["id"] = fmt.Sprintf("material-migrated-%d-%s", i, token()[:6])
			changed = true
		}
		if str(m["title"]) == "" {
			m["title"] = "未命名教学资料"
			changed = true
		}
		if m["body"] == nil {
			m["body"] = ""
			changed = true
		}
		materials = append(materials, m)
	}
	d["materials"] = materials

	usedCodes := map[string]bool{}
	rooms := make([]any, 0, len(arr(d["rooms"])))
	for i, raw := range arr(d["rooms"]) {
		r := obj(raw)
		if r == nil {
			changed = true
			continue
		}
		if str(r["id"]) == "" {
			r["id"] = fmt.Sprintf("room-migrated-%d-%s", i, token()[:6])
			changed = true
		}
		code := str(r["code"])
		if len(code) != 6 || usedCodes[code] {
			code = newRoomCode(usedCodes)
			r["code"] = code
			changed = true
		} else {
			usedCodes[code] = true
		}
		if str(r["title"]) == "" {
			r["title"] = "未命名课堂"
			changed = true
		}
		if str(r["topic"]) == "" {
			r["topic"] = "待补充知识点"
			changed = true
		}
		st := str(r["status"])
		if st != "draft" && st != "published" && st != "closed" {
			r["status"] = "draft"
			changed = true
		}
		if arr(r["students"]) == nil {
			r["students"] = []any{}
			changed = true
		}
		students := arr(r["students"])
		for j, sr := range students {
			ss := obj(sr)
			if ss == nil {
				students[j] = M{"id": token(), "name": "待确认学生", "stage": "first", "position": 0, "history": []any{}}
				changed = true
				continue
			}
			if str(ss["id"]) == "" {
				ss["id"] = token()
				changed = true
			}
			if str(ss["name"]) == "" {
				ss["name"] = "未命名学生"
				changed = true
			}
			stage := str(ss["stage"])
			if stage != "first" && stage != "follow" && stage != "retest" && stage != "done" {
				ss["stage"] = "first"
				changed = true
			}
			if ss["position"] == nil {
				ss["position"] = 0
				changed = true
			}
			if arr(ss["history"]) == nil {
				ss["history"] = []any{}
				changed = true
			}
		}
		r["students"] = students
		if arr(r["materialIds"]) == nil {
			r["materialIds"] = []any{}
			changed = true
		}
		if arr(r["materialSnapshots"]) == nil {
			r["materialSnapshots"] = []any{}
			changed = true
		}

		var snaps []any
		if arr(r["snapshots"]) != nil {
			for _, qraw := range arr(r["snapshots"]) {
				if q := normalizeQuestion(qraw); q != nil {
					snaps = append(snaps, q)
				} else {
					changed = true
				}
			}
		} else if obj(r["snapshot"]) != nil {
			if q := normalizeQuestion(r["snapshot"]); q != nil {
				snaps = []any{q}
				changed = true
			}
		}
		if len(snaps) == 0 && str(r["qid"]) != "" {
			for _, q := range bank {
				if str(obj(q)["id"]) == str(r["qid"]) {
					snaps = []any{clone(q)}
					changed = true
					break
				}
			}
		}
		if len(snaps) > 6 {
			snaps = snaps[:6]
			changed = true
		}
		if len(snaps) > 0 {
			r["snapshots"] = snaps
			r["snapshot"] = clone(snaps[0])
		}
		pool := make([]any, 0)
		for _, qraw := range arr(r["pool"]) {
			if q := normalizeQuestion(qraw); q != nil {
				pool = append(pool, q)
			} else {
				changed = true
			}
		}
		if len(pool) == 0 && len(snaps) > 0 {
			pool = clone(bank).([]any)
			if len(pool) > 0 {
				changed = true
			}
		}
		r["pool"] = pool

		// Build the course's assignment list. Rooms created by older builds hold a
		// single question set; that set becomes the first assignment.
		var as []any
		for _, araw := range arr(r["assignments"]) {
			a := obj(araw)
			if a == nil {
				changed = true
				continue
			}
			if str(a["id"]) == "" {
				a["id"] = fmt.Sprintf("%s-a%d-%s", str(r["id"]), len(as)+1, token()[:6])
				changed = true
			}
			if str(a["title"]) == "" {
				a["title"] = str(r["title"])
				changed = true
			}
			if str(a["topic"]) == "" {
				a["topic"] = str(r["topic"])
				changed = true
			}
			// Assignments are draft (hidden), published (answerable) or closed
			// (read-only); the course status is managed separately.
			if st := str(a["status"]); st != "draft" && st != "published" && st != "closed" {
				a["status"] = "draft"
				changed = true
			}
			var aSnaps []any
			for _, qraw := range arr(a["snapshots"]) {
				if q := normalizeQuestion(qraw); q != nil {
					aSnaps = append(aSnaps, q)
				} else {
					changed = true
				}
			}
			if len(aSnaps) == 0 && obj(a["snapshot"]) != nil {
				if q := normalizeQuestion(a["snapshot"]); q != nil {
					aSnaps = []any{q}
				}
			}
			if len(aSnaps) > 6 {
				aSnaps = aSnaps[:6]
				changed = true
			}
			subj := ""
			if len(aSnaps) > 0 {
				a["snapshots"] = aSnaps
				a["snapshot"] = clone(aSnaps[0])
				a["qid"] = obj(aSnaps[0])["id"]
				ids := make([]any, 0, len(aSnaps))
				for _, q := range aSnaps {
					ids = append(ids, obj(q)["id"])
				}
				a["qids"] = ids
				subj = qSubject(obj(aSnaps[0]))
			}
			var aPool []any
			for _, qraw := range arr(a["pool"]) {
				if q := normalizeQuestion(qraw); q != nil {
					aPool = append(aPool, q)
				} else {
					changed = true
				}
			}
			if len(aPool) == 0 {
				aPool = clone(pool).([]any)
			}
			if subj != "" {
				kept := make([]any, 0, len(aPool))
				for _, v := range aPool {
					if qSubject(obj(v)) == subj {
						kept = append(kept, v)
					}
				}
				if len(kept) != len(aPool) {
					changed = true
				}
				aPool = kept
				if len(aPool) == 0 {
					for _, q := range bank {
						if qSubject(obj(q)) == subj {
							aPool = append(aPool, clone(q))
						}
					}
				}
			}
			a["pool"] = aPool
			if arr(a["materialSnapshots"]) == nil {
				a["materialSnapshots"] = clone(arr(r["materialSnapshots"]))
			}
			if str(a["status"]) != "draft" && len(aSnaps) == 0 {
				a["status"] = "draft"
				changed = true
			}
			as = append(as, a)
		}
		if len(as) == 0 && len(snaps) > 0 {
			base := obj(snaps[0])
			ast := str(r["status"])
			if ast != "draft" {
				ast = "published"
			}
			a := M{"id": fmt.Sprintf("%s-a1", str(r["id"])), "title": str(r["title"]), "topic": str(r["topic"]), "status": ast, "snapshot": clone(base), "snapshots": clone(snaps), "qid": base["id"]}
			ids := make([]any, 0, len(snaps))
			for _, q := range snaps {
				ids = append(ids, obj(q)["id"])
			}
			a["qids"] = ids
			subj := qSubject(base)
			var aPool []any
			for _, v := range pool {
				if qSubject(obj(v)) == subj {
					aPool = append(aPool, v)
				}
			}
			if len(aPool) == 0 {
				for _, q := range bank {
					if qSubject(obj(q)) == subj {
						aPool = append(aPool, clone(q))
					}
				}
			}
			if len(aPool) != len(pool) {
				changed = true
			}
			a["pool"] = aPool
			a["materialSnapshots"] = clone(arr(r["materialSnapshots"]))
			as = []any{a}
			changed = true
		}
		if len(as) > 0 {
			r["assignments"] = as
			// Mirror the latest published assignment into legacy room fields used by
			// teacher analytics; a retracted assignment must not resurface here.
			var last M
			for _, av := range as {
				if a := obj(av); str(a["status"]) != "draft" {
					last = a
				}
			}
			if last != nil {
				r["snapshots"] = clone(last["snapshots"])
				r["snapshot"] = clone(last["snapshot"])
				r["pool"] = clone(last["pool"])
				r["qid"] = last["qid"]
			} else {
				r["snapshots"] = []any{}
				delete(r, "snapshot")
				r["pool"] = []any{}
				delete(r, "qid")
			}
		}
		// Migrate students' legacy stage/position fields into per-assignment progress.
		for _, sraw := range arr(r["students"]) {
			ss := obj(sraw)
			if ss == nil {
				continue
			}
			prog := obj(ss["progress"])
			if prog == nil {
				prog = M{}
				changed = true
			}
			if len(as) > 0 && len(prog) == 0 {
				target := obj(as[0])
				for _, v := range as {
					if a := obj(v); str(a["status"]) == "published" {
						target = a
						break
					}
				}
				if target != nil {
					pr := M{"stage": str(ss["stage"]), "position": num(ss["position"]), "history": arr(ss["history"]), "first": ss["first"], "follow": ss["follow"], "retest": ss["retest"]}
					if str(pr["stage"]) == "" {
						pr["stage"] = "first"
					}
					if pr["history"] == nil {
						pr["history"] = []any{}
					}
					for _, k := range []string{"error", "followQuestion", "practice", "aiNote"} {
						if ss[k] != nil {
							pr[k] = ss[k]
						}
					}
					prog[str(target["id"])] = pr
				}
			}
			ss["progress"] = prog
		}
		// Repair follow-up/retest questions left over from earlier builds that
		// mixed subjects into a single room's question pool.
		for _, av := range as {
			aobj := obj(av)
			aqs := snapshots(aobj)
			if len(aqs) == 0 {
				continue
			}
			subj := qSubject(obj(aqs[0]))
			if subj == "" {
				continue
			}
			for _, sraw := range arr(r["students"]) {
				ss := obj(sraw)
				if ss == nil {
					continue
				}
				p := obj(obj(ss["progress"])[str(aobj["id"])])
				if p == nil {
					continue
				}
				if f := obj(p["followQuestion"]); f != nil && qSubject(f) != subj {
					delete(p, "followQuestion")
					if str(p["stage"]) == "follow" {
						p["stage"] = "retest"
					}
					changed = true
				}
				if pr := obj(p["practice"]); pr != nil && qSubject(pr) != subj {
					if rep := retestForSubject(aobj, subj); rep != nil {
						p["practice"] = clone(rep)
					} else {
						delete(p, "practice")
						if str(p["stage"]) == "retest" || str(p["stage"]) == "follow" {
							p["stage"] = "done"
							p["noRetest"] = true
						}
					}
					changed = true
				}
				syncStudentLegacy(ss, p)
			}
		}
		rooms = append(rooms, r)
	}
	d["rooms"] = rooms
	if selected := str(d["selected"]); selected != "" {
		found := false
		for _, rr := range rooms {
			if str(obj(rr)["id"]) == selected {
				found = true
				break
			}
		}
		if !found {
			d["selected"] = nil
			changed = true
		}
	}
	if d["selected"] == nil && len(rooms) > 0 {
		d["selected"] = obj(rooms[0])["id"]
		changed = true
	}
	return d, changed
}
func revFile() string { return file + ".rev" }
func loadRev() bool {
	b, e := os.ReadFile(revFile())
	if e != nil {
		return false
	}
	var n int
	if _, e := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &n); e == nil && n > 0 {
		rev = n
		return true
	}
	return false
}
func saveRev(n int) { _ = os.WriteFile(revFile(), []byte(fmt.Sprint(n)), 0600) }

func commit(next M) error {
	// Keep the last good file so an accidental overwrite can be undone.
	if b, e := os.ReadFile(file); e == nil {
		_ = os.WriteFile(file+".prev", b, 0600)
	}
	if e := persist(next); e != nil {
		return e
	}
	db = next
	rev++
	saveRev(rev)
	return nil
}
func snapshots(r M) []any {
	a := arr(r["snapshots"])
	if len(a) == 0 && obj(r["snapshot"]) != nil {
		return []any{r["snapshot"]}
	}
	return a
}
func active(r, s M) M {
	a := snapshots(r)
	p := num(s["position"])
	if p < 0 || p >= len(a) {
		return nil
	}
	return obj(a[p])
}
// qSubject returns a question's subject, treating legacy questions as mathematics.
func qSubject(q M) string {
	if q == nil {
		return ""
	}
	if s := strings.TrimSpace(str(q["subject"])); s != "" {
		return s
	}
	return "数学"
}

func assignments(r M) []any { return arr(r["assignments"]) }
func findAssignment(r M, id string) M {
	return find(assignments(r), "id", id)
}
func assignmentSnapshots(a M) []any {
	s := arr(a["snapshots"])
	if len(s) == 0 && obj(a["snapshot"]) != nil {
		return []any{a["snapshot"]}
	}
	return s
}
func publishedAssignments(r M) []any {
	var out []any
	for _, v := range assignments(r) {
		if a := obj(v); a != nil && str(a["status"]) == "published" {
			out = append(out, a)
		}
	}
	return out
}
func defaultAssignment(r M) M {
	pa := publishedAssignments(r)
	if len(pa) == 0 {
		return nil
	}
	return obj(pa[len(pa)-1])
}
func progressOf(s M, aid string) M {
	return obj(obj(s["progress"])[aid])
}
func ensureProgress(s M, aid string) M {
	prog := obj(s["progress"])
	if prog == nil {
		prog = M{}
		s["progress"] = prog
	}
	p := obj(prog[aid])
	if p == nil {
		p = M{"stage": "first", "position": 0, "history": []any{}, "first": nil, "follow": nil, "retest": nil}
		prog[aid] = p
	}
	return p
}

// pickFollow keeps follow-up questions inside the original question's subject,
// preferring the same knowledge point. It returns nil when the subject has none.
func pickFollow(r M, q M) M {
	if q == nil {
		return nil
	}
	subj, topic := qSubject(q), str(q["topic"])
	var sameTopic, sameSubject M
	for _, v := range arr(r["pool"]) {
		c := obj(v)
		if c == nil || str(c["kind"]) != "追问" || !yes(c["reviewed"]) || qSubject(c) != subj {
			continue
		}
		if sameSubject == nil {
			sameSubject = c
		}
		if str(c["topic"]) == topic && sameTopic == nil {
			sameTopic = c
		}
	}
	if sameTopic != nil {
		return sameTopic
	}
	return sameSubject
}

// assignRetest chooses a retest question from the same subject as the answered
// question and stores it in the student's progress. Cross-subject questions are
// never selected. It returns false when the subject has no retest available.
func assignRetest(r, p, q M) bool {
	if q == nil {
		return false
	}
	subj, topic := qSubject(q), str(q["topic"])
	var sameTopic, sameSubject M
	for _, v := range arr(r["pool"]) {
		c := obj(v)
		if c == nil || str(c["kind"]) != "复测" || !yes(c["reviewed"]) || qSubject(c) != subj {
			continue
		}
		if sameSubject == nil {
			sameSubject = c
		}
		if str(c["topic"]) == topic && sameTopic == nil {
			sameTopic = c
		}
	}
	pick := sameTopic
	if pick == nil {
		pick = sameSubject
	}
	if pick == nil {
		return false
	}
	p["practice"] = clone(pick)
	p["stage"] = "retest"
	return true
}

// retestForSubject returns a reviewed retest question for the given subject.
func retestForSubject(a M, subj string) M {
	for _, v := range arr(a["pool"]) {
		c := obj(v)
		if c != nil && str(c["kind"]) == "复测" && yes(c["reviewed"]) && qSubject(c) == subj {
			return c
		}
	}
	return nil
}

// syncStudentLegacy keeps the legacy room-level student fields aligned with the
// latest progress entry so existing teacher analytics keep working.
func syncStudentLegacy(s, p M) {
	if p == nil {
		return
	}
	for _, k := range []string{"stage", "position", "first", "follow", "retest", "history"} {
		s[k] = p[k]
	}
	for _, k := range []string{"error", "followQuestion", "practice", "aiNote", "noRetest"} {
		if p[k] == nil {
			delete(s, k)
		} else {
			s[k] = p[k]
		}
	}
}

func publicQ(q M) M {
	if q == nil {
		return nil
	}
	return M{"id": q["id"], "title": q["title"], "formula": q["formula"], "options": q["options"], "topic": q["topic"]}
}

// visibleAssignments are shown to students: published (answerable) and closed
// (read-only). Draft assignments stay hidden.
func visibleAssignments(r M) []any {
	var out []any
	for _, v := range assignments(r) {
		if a := obj(v); a != nil && (str(a["status"]) == "published" || str(a["status"]) == "closed") {
			out = append(out, a)
		}
	}
	return out
}

// viewCourse renders a student's course: the assignment list plus, when aid is
// provided, that assignment's question and progress.
func viewCourse(r, s M, aid string) M {
	list := make([]any, 0)
	for _, av := range visibleAssignments(r) {
		a := obj(av)
		total := len(assignmentSnapshots(a))
		p := progressOf(s, str(a["id"]))
		done, state, stage := 0, "notstarted", "first"
		if p != nil {
			stage = str(p["stage"])
			done = len(arr(p["history"]))
			if stage == "done" {
				done++
			}
			if done > 0 || stage != "first" {
				state = "inprogress"
			}
		}
		if total > 0 && done >= total {
			state = "done"
		}
		if str(a["status"]) == "closed" && state != "done" {
			state = "closed"
		}
		list = append(list, M{"id": a["id"], "title": a["title"], "topic": a["topic"], "status": a["status"], "total": total, "done": done, "state": state})
	}
	v := M{"course": M{"title": r["title"], "topic": r["topic"], "code": r["code"], "status": r["status"]}, "token": s["id"], "name": s["name"], "assignments": list, "materials": r["materialSnapshots"]}
	if aid == "" {
		return v
	}
	a := findAssignment(r, aid)
	if a == nil || (str(a["status"]) != "published" && str(a["status"]) != "closed") {
		return v
	}
	qs := assignmentSnapshots(a)
	p := progressOf(s, aid)
	stage, pos := "first", 0
	if p != nil {
		stage, pos = str(p["stage"]), num(p["position"])
	}
	var q M
	if pos >= 0 && pos < len(qs) {
		q = obj(qs[pos])
	}
	if stage == "follow" && p != nil {
		q = obj(p["followQuestion"])
	}
	if (stage == "retest" || stage == "done") && p != nil {
		q = obj(p["practice"])
	}
	act := M{"assignment": a["id"], "title": a["title"], "topic": a["topic"], "status": a["status"], "stage": stage, "position": pos, "total": len(qs), "question": publicQ(q), "noRetest": false}
	if p != nil {
		act["first"], act["follow"], act["retest"] = p["first"], p["follow"], p["retest"]
		if p["error"] != nil {
			act["error"] = p["error"]
		}
		if p["aiNote"] != nil {
			act["aiNote"] = p["aiNote"]
		}
		act["noRetest"] = yes(p["noRetest"])
	}
	if stage == "done" && q != nil {
		opts := arr(q["options"])
		i := num(q["answer"])
		if i >= 0 && i < len(opts) {
			act["reference"] = opts[i]
		}
	}
	v["active"] = act
	return v
}
func locate(d M, t string) (M, M) {
	if t == "" {
		return nil, nil
	}
	for _, x := range arr(d["rooms"]) {
		r := obj(x)
		if s := find(arr(r["students"]), "id", t); s != nil {
			return r, s
		}
	}
	return nil, nil
}
func validQ(q M) bool {
	if q == nil || str(q["id"]) == "" || str(q["title"]) == "" || str(q["formula"]) == "" || str(q["topic"]) == "" {
		return false
	}
	k := str(q["kind"])
	if k != "诊断" && k != "追问" && k != "复测" {
		return false
	}
	o := arr(q["options"])
	a, ok := q["answer"].(float64)
	if !ok || a != float64(int(a)) || a < 0 || int(a) >= len(o) || len(o) < 2 || len(o) > 6 {
		return false
	}
	for _, v := range o {
		if str(v) == "" {
			return false
		}
	}
	return true
}
func valid(d M) bool {
	if d == nil || num(d["version"]) != 3 || arr(d["rooms"]) == nil || arr(d["bank"]) == nil || arr(d["materials"]) == nil {
		return false
	}
	for _, x := range arr(d["bank"]) {
		if !validQ(obj(x)) {
			return false
		}
	}
	ids := map[string]bool{}
	codes := map[string]bool{}
	for _, x := range arr(d["rooms"]) {
		r := obj(x)
		id, code := str(r["id"]), str(r["code"])
		if id == "" || len(code) != 6 || ids[id] || codes[code] || str(r["title"]) == "" || arr(r["students"]) == nil {
			return false
		}
		ids[id] = true
		codes[code] = true
		st := str(r["status"])
		if st != "draft" && st != "published" && st != "closed" {
			return false
		}
		if st != "draft" {
			// An open course may not have homework yet, so an empty question set is allowed.
			qs := snapshots(r)
			if len(qs) > 6 {
				return false
			}
			for _, q := range qs {
				if !validQ(obj(q)) {
					return false
				}
			}
			for _, q := range arr(r["pool"]) {
				if !validQ(obj(q)) {
					return false
				}
			}
		}
		if as := arr(r["assignments"]); as != nil {
			aids := map[string]bool{}
			for _, av := range as {
				a := obj(av)
				if a == nil || str(a["id"]) == "" || aids[str(a["id"])] {
					return false
				}
				aids[str(a["id"])] = true
				ast := str(a["status"])
				if ast != "draft" && ast != "published" && ast != "closed" {
					return false
				}
				if ast != "draft" {
					aqs := snapshots(a)
					if len(aqs) < 1 || len(aqs) > 6 {
						return false
					}
					for _, q := range aqs {
						if !validQ(obj(q)) {
							return false
						}
					}
					for _, q := range arr(a["pool"]) {
						if !validQ(obj(q)) {
							return false
						}
					}
				}
			}
		}
	}
	return true
}
func normalizeSystemProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, ";") {
		parts := strings.Split(raw, ";")
		httpProxy := ""
		raw = ""
		for _, part := range parts {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(kv[0])) {
			case "https":
				raw = strings.TrimSpace(kv[1])
			case "http":
				httpProxy = strings.TrimSpace(kv[1])
			}
		}
		if raw == "" {
			raw = httpProxy
		}
	}
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return raw
}

var systemProxyOnce sync.Once
var cachedSystemProxy *url.URL

func externalProxy(r *http.Request) (*url.URL, error) {
	host := r.URL.Hostname()
	if host == "localhost" || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback() {
		return nil, nil
	}
	if u, e := http.ProxyFromEnvironment(r); u != nil || e != nil {
		return u, e
	}
	systemProxyOnce.Do(func() {
		raw := systemProxy()
		if u, e := url.Parse(raw); e == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			cachedSystemProxy = u
		}
	})
	return cachedSystemProxy, nil
}

func externalHTTPClient(timeout time.Duration) http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = externalProxy
	return http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func callAI(c M, system string, payload any) (string, error) {
	if c == nil {
		return "", fmt.Errorf("未配置 AI")
	}
	raw, _ := json.Marshal(payload)
	return callMessages(c, []M{{"role": "system", "content": system}, {"role": "user", "content": string(raw)}})
}
func callMessages(c M, messages []M) (string, error) {
	if c == nil {
		return "", fmt.Errorf("未配置 AI")
	}
	b, _ := json.Marshal(M{"model": c["model"], "messages": messages})
	req, e := http.NewRequest("POST", str(c["url"]), bytes.NewReader(b))
	if e != nil {
		return "", e
	}
	req.Header.Set("Content-Type", "application/json")
	if k := str(c["key"]); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	client := externalHTTPClient(150 * time.Second)
	res, e := client.Do(req)
	if e != nil {
		if strings.Contains(str(c["url"]), "127.0.0.1") || strings.Contains(str(c["url"]), "localhost") {
			return "", fmt.Errorf("本机模型未启动或已退出，请先运行 Ollama")
		}
		return "", fmt.Errorf("模型连接失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("模型 HTTP %d", res.StatusCode)
	}
	var a M
	if json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&a) != nil {
		return "", fmt.Errorf("模型响应无效")
	}
	ch := arr(a["choices"])
	if len(ch) == 0 {
		return "", fmt.Errorf("模型无输出")
	}
	t := str(obj(obj(ch[0])["message"])["content"])
	if t == "" {
		return "", fmt.Errorf("模型无文本")
	}
	return t, nil
}

func runAIConnectionTest(provider, kind string) (int, error) {
	if !validAIProvider(provider) || (kind != "text" && kind != "vision") {
		return 400, fmt.Errorf("未知平台或测试类型")
	}
	if kind == "vision" {
		mu.Lock()
		hasVision := aiState != nil && providerVisionConfig(aiState.Providers[provider]) != nil
		mu.Unlock()
		if !hasVision {
			return 400, fmt.Errorf("请先在配置中填写支持图片输入的视觉模型")
		}
	}
	mu.Lock()
	if aiState == nil {
		mu.Unlock()
		return 503, fmt.Errorf("AI 配置尚未初始化")
	}
	p := aiState.Providers[provider]
	var c M
	if kind == "vision" {
		c = providerVisionConfig(p)
	} else {
		c = providerTextConfig(p)
	}
	mu.Unlock()
	if c == nil {
		return 503, fmt.Errorf("请先完整配置接口和模型")
	}

	var e error
	if kind == "vision" {
		var buf bytes.Buffer
		if e = jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 16, 16)), nil); e == nil {
			data := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
			_, e = callMessages(c, []M{
				{"role": "system", "content": "这是视觉模型连接测试。请仅回复 OK。"},
				{"role": "user", "content": []M{{"type": "text", "text": "确认你能接收这张测试图片。"}, {"type": "image_url", "image_url": M{"url": data}}}},
			})
		}
	} else {
		_, e = callAI(c, "这是文本模型连接测试，请仅回复 OK。", M{"test": true})
	}

	mu.Lock()
	defer mu.Unlock()
	next := cloneAISettings(aiState)
	p = next.Providers[provider]
	message := ""
	if e != nil {
		message = e.Error()
	}
	if kind == "vision" {
		p.VisionTestedAt = tm()
		p.VisionTestOK = e == nil
		p.VisionTestError = message
	} else {
		p.TestedAt = tm()
		p.TestOK = e == nil
		p.TestError = message
	}
	if saveErr := storeAISettingsLocked(next); saveErr != nil {
		return 500, fmt.Errorf("测试状态保存失败：%w", saveErr)
	}
	if e != nil {
		return 502, e
	}
	return 200, nil
}

func studentAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "请求方式错误")
		return
	}
	x, ok := read(w, r)
	if !ok {
		return
	}
	action := str(x["action"])
	aid := strings.TrimSpace(str(x["assignment"]))
	mu.Lock()
	defer mu.Unlock()
	next := obj(clone(db))
	var room, s M
	if action == "join" {
		room = find(arr(next["rooms"]), "code", strings.TrimSpace(str(x["code"])))
		name := strings.TrimSpace(str(x["name"]))
		if room == nil || str(room["status"]) != "published" || name == "" || len([]rune(name)) > 40 {
			fail(w, 400, "课程未发布或昵称无效")
			return
		}
		if t := str(x["resume"]); t != "" {
			s = find(arr(room["students"]), "id", t)
			if s == nil || str(s["name"]) != name {
				fail(w, 403, "恢复码与昵称不匹配")
				return
			}
			write(w, 200, viewCourse(room, s, ""))
			return
		}
		if len(arr(room["students"])) >= 200 {
			fail(w, 400, "课程人数已达上限")
			return
		}
		s = M{"id": token(), "name": name, "joined": tm(), "progress": M{}, "stage": "first", "position": 0, "history": []any{}, "first": nil, "follow": nil, "retest": nil}
		room["students"] = append(arr(room["students"]), s)
	} else {
		room, s = locate(next, str(x["token"]))
		if s == nil {
			fail(w, 404, "学习记录不存在，请重新加入")
			return
		}
		if action == "state" {
			write(w, 200, viewCourse(room, s, aid))
			return
		}
		if str(room["status"]) != "published" {
			fail(w, 409, "课程已结束")
			return
		}
		a := findAssignment(room, aid)
		if a == nil || str(a["status"]) != "published" {
			fail(w, 400, "请先选择一个进行中的作业")
			return
		}
		p := ensureProgress(s, aid)
		stage := str(p["stage"])
		if str(x["stage"]) != stage || num(x["position"]) != num(p["position"]) {
			fail(w, 409, "学习进度已变化，请刷新")
			return
		}
		qs := assignmentSnapshots(a)
		if action == "next" {
			pos := num(p["position"])
			if stage != "done" || pos+1 >= len(qs) {
				fail(w, 400, "没有下一题")
				return
			}
			h := M{"stage": "done", "question": obj(qs[pos])}
			for _, k := range []string{"first", "follow", "retest", "error", "followQuestion", "practice", "aiNote"} {
				h[k] = p[k]
			}
			p["history"] = append(arr(p["history"]), h)
			p["position"] = pos + 1
			p["stage"] = "first"
			for _, k := range []string{"first", "follow", "retest"} {
				p[k] = nil
			}
			for _, k := range []string{"error", "followQuestion", "practice", "aiNote", "noRetest"} {
				delete(p, k)
			}
		} else if action == "answer" {
			// Follow-up and retest questions must come from this assignment's own
			// pool, not the room mirror (which tracks the latest assignment).
			poolCtx := M{"pool": a["pool"]}
			var q M
			if stage == "follow" {
				q = obj(p["followQuestion"])
			} else if stage == "retest" {
				q = obj(p["practice"])
			} else if stage == "first" {
				pos := num(p["position"])
				if pos >= 0 && pos < len(qs) {
					q = obj(qs[pos])
				}
			} else {
				fail(w, 400, "本题已完成")
				return
			}
			i, isNum := x["index"].(float64)
			opts := arr(q["options"])
			if q == nil || !isNum || i != float64(int(i)) || i < 0 || int(i) >= len(opts) || str(q["id"]) != str(x["question_id"]) {
				fail(w, 400, "答案无效或题目已调整，请刷新")
				return
			}
			correct := int(i) == num(q["answer"])
			ans := M{"index": int(i), "text": opts[int(i)], "correct": correct, "time": tm(), "questionId": q["id"]}
			if stage == "first" {
				p["first"] = ans
				err := "unknown"
				if correct {
					err = "correct"
				} else if v := str(obj(q["errors"])[fmt.Sprint(int(i))]); v != "" {
					err = v
				}
				p["error"] = err
				if !correct {
					if f := pickFollow(poolCtx, q); f != nil {
						p["followQuestion"] = clone(f)
						p["stage"] = "follow"
					}
				}
				if str(p["stage"]) != "follow" && !assignRetest(poolCtx, p, q) {
					// This subject has no retest question: finish honestly instead of borrowing another subject.
					p["practice"] = nil
					p["retest"] = nil
					p["stage"] = "done"
					p["noRetest"] = true
				}
			} else if stage == "follow" {
				p["follow"] = ans
				if str(p["error"]) == "chain" && !correct {
					p["error"] = "linear"
				}
				if !assignRetest(poolCtx, p, q) {
					p["practice"] = nil
					p["retest"] = nil
					p["stage"] = "done"
					p["noRetest"] = true
				}
			} else {
				p["retest"] = ans
				p["stage"] = "done"
			}
		} else {
			fail(w, 400, "未知操作")
			return
		}
		syncStudentLegacy(s, p)
	}
	if e := commit(next); e != nil {
		fail(w, 500, "保存失败，请检查磁盘权限")
		return
	}
	write(w, 200, viewCourse(room, s, aid))
}
func handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.URL.Path {
	case "/health":
		write(w, 200, M{"ok": true, "service": "ZhiJie Classroom", "version": "0.9.8"})
	case "/check":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>知阶课堂 · 连接检查</title><style>body{font:16px/1.7 system-ui,sans-serif;background:#f2f6f5;color:#173840;margin:0;padding:24px}main{max-width:680px;margin:40px auto;background:white;padding:26px;border-radius:16px;border:1px solid #d9e4e4}a{color:#12675e;display:block;margin:12px 0;font-weight:700}small{color:#536977}</style><main><h1>知阶课堂连接检查</h1><p>服务端正在运行 · V0.9.8</p><a href="/health">查看服务状态</a><a href="/student">打开学生课堂</a><a href="/self">打开AI自学空间</a><p>教师端需要使用启动窗口中带有访问密钥的 Teacher URL；如果该地址打不开，请确认启动窗口未关闭。</p><small>手机请与电脑连接同一个允许设备互访的Wi-Fi。此页面可打开，表示当前设备已经连接服务端，不代表AI或扫码已通过测试。</small></main></html>`)
	case "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
	case "/", "/teacher":
		if !local(r) || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("key")), []byte(key)) != 1 {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/check", 303)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(403)
			fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><main style="max-width:620px;margin:48px auto;padding:24px;font:17px/1.8 system-ui"><h1>教师端访问受限</h1><p>请在运行服务的电脑上，复制本次启动窗口中的完整 Teacher URL（包含 key）。每次重启后地址会更新。手机请打开学生端。</p><p><a href="/check">连接检查</a> · <a href="/student">学生端</a> · <a href="/self">AI自学</a></p></main>`)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(teacher)
	case "/isbn.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Write(isbnScript)
	case "/qrcode.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Write(qrScript)
	case "/self":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(selfPage)
	case "/api/study-archive":
		archiveAPI(w, r)
	case "/api/self-vision":
		visionAPI(w, r)
	case "/api/book", "/api/self-ai", "/api/resources", "/api/catalog":
		selfAPI(w, r)
	case "/student":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(student)
	case "/api/student":
		studentAPI(w, r)
	case "/api/teacher", "/api/info", "/api/ai/config", "/api/ai/run", "/api/ai/test":
		if !auth(r) {
			fail(w, 403, "仅允许本机教师访问")
			return
		}
		if r.URL.Path == "/api/ai/run" {
			if r.Method != "POST" {
				fail(w, 405, "请求方式错误")
				return
			}
			x, ok := read(w, r)
			if !ok {
				return
			}
			c := textAIConfig()
			if c == nil {
				fail(w, 503, "教师尚未启用完整的文本 AI 配置")
				return
			}
			t, e := callAI(c, str(x["system"]), x["payload"])
			if e != nil {
				fail(w, 502, e.Error())
				return
			}
			write(w, 200, M{"text": t})
			return
		}
		if r.URL.Path == "/api/ai/test" {
			if r.Method != "POST" {
				fail(w, 405, "请求方式错误")
				return
			}
			x, ok := read(w, r)
			if !ok {
				return
			}
			status, e := runAIConnectionTest(str(x["provider"]), str(x["kind"]))
			if e != nil {
				fail(w, status, e.Error())
				return
			}
			mu.Lock()
			state := publicAISettingsLocked()
			mu.Unlock()
			write(w, 200, M{"ok": true, "state": state})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/info":
			if r.Method != "GET" {
				fail(w, 405, "请求方式错误")
				return
			}
			c := activeTextAIConfigLocked()
			provider := ""
			if aiState != nil {
				provider = aiState.Active
			}
			write(w, 200, M{"urls": urls, "ai": c != nil, "model": str(c["model"]), "provider": provider, "aiConfig": publicAISettingsLocked(), "selfCode": selfCode})
		case "/api/ai/config":
			if r.Method == "GET" {
				write(w, 200, publicAISettingsLocked())
				return
			}
			if r.Method != "POST" {
				fail(w, 405, "请求方式错误")
				return
			}
			x, ok := read(w, r)
			if !ok {
				return
			}
			action := str(x["action"])
			if action == "" && len(x) == 0 {
				action = "disable"
			}
			next := cloneAISettings(aiState)
			switch action {
			case "save":
				provider := str(x["provider"])
				if !validAIProvider(provider) {
					fail(w, 400, "未知 AI 平台")
					return
				}
				p := next.Providers[provider]
				key := strings.TrimSpace(str(x["key"]))
				if key == "" {
					key = p.Key
				}
				updated := &aiProviderSettings{
					URL: strings.TrimSpace(str(x["url"])), Model: strings.TrimSpace(str(x["model"])),
					VisionModel: strings.TrimSpace(str(x["visionModel"])), Key: key,
				}
				if validateAIEndpoint(updated.URL) != nil || updated.Model == "" {
					fail(w, 400, "请填写本机模型接口和文本模型名称")
					return
				}
				if provider != providerLocal && key == "" {
					fail(w, 400, "云端模型需要填写 API Key")
					return
				}
				if p.URL == updated.URL && p.Model == updated.Model && p.Key == updated.Key {
					updated.TestedAt, updated.TestOK, updated.TestError = p.TestedAt, p.TestOK, p.TestError
				}
				if p.URL == updated.URL && p.VisionModel == updated.VisionModel && p.Key == updated.Key {
					updated.VisionTestedAt, updated.VisionTestOK, updated.VisionTestError = p.VisionTestedAt, p.VisionTestOK, p.VisionTestError
				}
				next.Providers[provider] = updated
				next.Active = provider
				next.Enabled = true
			case "activate":
				provider := str(x["provider"])
				if !validAIProvider(provider) || providerTextConfig(next.Providers[provider]) == nil {
					fail(w, 400, "请先完整配置要启用的平台")
					return
				}
				next.Active = provider
				next.Enabled = true
			case "disable":
				next.Enabled = false
			case "clear":
				provider := str(x["provider"])
				if provider == "" {
					next = newAISettings()
				} else {
					if !validAIProvider(provider) {
						fail(w, 400, "未知 AI 平台")
						return
					}
					next.Providers[provider] = aiProviderDefaults(provider)
					if next.Active == provider {
						next.Enabled = false
					}
				}
			default:
				fail(w, 400, "未知配置操作")
				return
			}
			if e := storeAISettingsLocked(next); e != nil {
				fail(w, 500, "AI 配置保存失败："+e.Error())
				return
			}
			write(w, 200, M{"ok": true, "state": publicAISettingsLocked()})
		case "/api/teacher":
			if r.Method == "GET" {
				write(w, 200, M{"db": db, "rev": rev})
				return
			}
			if r.Method != "POST" {
				fail(w, 405, "请求方式错误")
				return
			}
			x, ok := read(w, r)
			if !ok {
				return
			}
			if num(x["rev"]) != rev {
				write(w, 409, M{"db": db, "rev": rev})
				return
			}
			d := obj(x["db"])
			if !valid(d) {
				fail(w, 400, "数据结构校验失败")
				return
			}
			if !yes(x["allowEmpty"]) && len(arr(d["rooms"])) == 0 && len(arr(db["rooms"])) > 0 {
				write(w, 409, M{"db": db, "rev": rev, "error": "服务端仍有课程，已阻止空课程列表覆盖。如确需清空，请在页面删除课程或使用重置。"})
				return
			}
			if e := commit(d); e != nil {
				fail(w, 500, "保存失败：请检查目录写入权限")
				return
			}
			write(w, 200, M{"rev": rev})
		}
	default:
		http.NotFound(w, r)
	}
}

// isCDrivePath is deliberately platform-independent so the Windows drive guard can be unit-tested on other systems.
func isCDrivePath(p string) bool {
	p = strings.TrimSpace(strings.ReplaceAll(p, "/", `\`))
	p = strings.TrimPrefix(p, `\\?\`)
	return len(p) >= 2 && p[1] == ':' && (p[0] == 'C' || p[0] == 'c')
}

// lanIPv4 reports whether an interface address can be advertised as a phone-accessible URL.
// Some campus/hotspot networks hand out public or 100.x addresses instead of RFC1918 ones,
// so only loopback, link-local and unspecified addresses are excluded.
func lanIPv4(ip net.IP) bool {
	if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
		return false
	}
	return true
}

func main() {
	exe, e := os.Executable()
	if e != nil {
		fmt.Println("无法确定程序所在目录：" + e.Error())
		return
	}
	if resolved, er := filepath.EvalSymlinks(exe); er == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	// User requirement: this application must never place its data in C:\ or silently fall back to AppData.
	// The whole extracted folder must be moved to D:, E:, or another non-C drive before launch.
	if runtime.GOOS == "windows" && isCDrivePath(dir) {
		fmt.Println("已停止启动：根据使用要求，知阶课堂不会向 C 盘写入任何应用数据。")
		fmt.Println("请先将整个解压文件夹（包括 ZhiStep.exe 和启动脚本）移动到 D 盘、E 盘或其他非 C 盘可写目录。")
		fmt.Println("示例：" + `D:\知阶课堂\` + "；然后重新双击“启动知阶课堂.bat”。")
		return
	}
	release, lockErr := lockDirectory(filepath.Join(dir, ".zhistep.lock"))
	if lockErr != nil {
		fmt.Println("Cannot start: another instance may be using this folder, or the directory is not writable. Close the previous service window. Error: ", lockErr)
		return
	}
	defer release()
	file = filepath.Join(dir, "classroom-data.json")
	aiFile = filepath.Join(dir, "ai-config.json")
	// Data is stored only beside the executable. If this directory is not writable, stop instead of falling back to C:\AppData.
	f, probeErr := os.CreateTemp(dir, ".zhijie-write-test-*")
	if probeErr != nil {
		fmt.Println("无法在软件所在目录保存数据，程序已停止，没有改写其他位置。")
		fmt.Println("请将整个软件文件夹移动到 D 盘、E 盘或其他可写目录。错误：" + probeErr.Error())
		return
	}
	probeName := f.Name()
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(probeName)
		fmt.Println("目录写入检查失败：" + closeErr.Error())
		return
	}
	if removeErr := os.Remove(probeName); removeErr != nil {
		fmt.Println("无法清理目录写入测试文件：" + removeErr.Error())
		return
	}
	fmt.Println("Data file: " + file)
	restoreInterruptedWrite()
	if e := loadAISettings(); e != nil {
		fmt.Println(e)
	}
	if b, e := os.ReadFile(file); e == nil {
		if json.Unmarshal(b, &db) != nil {
			fmt.Println("数据文件不是有效 JSON。原文件未修改，请先复制备份后再处理：" + file)
			return
		}
		var migrated bool
		db, migrated = migrateData(db)
		if !valid(db) {
			fmt.Println("数据结构仍无法安全识别，原文件未修改。请保留 classroom-data.json 并反馈此提示。")
			return
		}
		if migrated {
			pre := file + ".pre-v092.bak"
			if cpErr := os.WriteFile(pre, b, 0600); cpErr != nil {
				fmt.Println("旧数据备份失败，停止自动迁移：" + cpErr.Error())
				return
			}
			if saveErr := persist(db); saveErr != nil {
				fmt.Println("数据迁移保存失败，旧数据备份保留在：" + pre + "；错误：" + saveErr.Error())
				return
			}
			fmt.Println("已兼容旧版数据，迁移前备份：" + pre)
		}
	} else if os.IsNotExist(e) {
		if json.Unmarshal(seed, &db) != nil || !valid(db) {
			fmt.Println("内置初始化数据无效")
			return
		}
	} else {
		fmt.Println(e)
		return
	}
	key = token()
	if !loadRev() && len(arr(db["rooms"])) > 0 {
		// No revision record yet: start high so a stale browser page cannot match.
		rev = 1000
	}
	selfCode = token()[:10]
	fmt.Println("Self-study AI access code (share with trusted students only): " + selfCode)
	ln, e := net.Listen("tcp4", ":8000")
	if e != nil {
		ln, e = net.Listen("tcp4", ":0")
	}
	if e != nil {
		fmt.Println(e)
		return
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ips, _ := net.InterfaceAddrs()
	for _, a := range ips {
		ip, _, e := net.ParseCIDR(a.String())
		if e == nil && lanIPv4(ip) {
			urls = append(urls, fmt.Sprintf("http://%s:%d/student", ip.String(), port))
		}
	}
	certPath, keyPath := filepath.Join(dir, "tls-cert.pem"), filepath.Join(dir, "tls-key.pem")
	// Optional trusted certificate deployment; HTTP remains available for photo capture.
	if _, ce := os.Stat(certPath); ce == nil {
		if _, ke := os.Stat(keyPath); ke == nil {
			if tlsListener, te := net.Listen("tcp4", ":8443"); te == nil {
				for _, a := range ips {
					ip, _, er := net.ParseCIDR(a.String())
					if er == nil && lanIPv4(ip) {
						urls = append(urls, fmt.Sprintf("https://%s:8443/student", ip.String()))
					}
				}
				go func() {
					ts := http.Server{Handler: http.HandlerFunc(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 240 * time.Second, IdleTimeout: 60 * time.Second}
					fmt.Println("Optional HTTPS listener:", ts.ServeTLS(tlsListener, certPath, keyPath))
				}()
			} else {
				fmt.Println("HTTPS port unavailable:", te)
			}
		}
	}
	teacherURL := fmt.Sprintf("http://127.0.0.1:%d/teacher?key=%s", port, key)
	fmt.Println("ZhiStep Classroom V0.9.8\nTeacher URL (private):\n" + teacherURL + "\nStudent URL(s):\n" + strings.Join(urls, "\n"))
	fmt.Printf("Connection check: http://127.0.0.1:%d/check\n", port)
	if len(urls) == 0 {
		fmt.Println("No private IPv4 address detected. Connect to Wi-Fi and restart before testing the phone.")
	}
	fmt.Println("Keep this window open. Allow private-network firewall access if prompted.")
	if runtime.GOOS == "windows" {
		if er := exec.Command("rundll32", "url.dll,FileProtocolHandler", teacherURL).Start(); er != nil {
			fmt.Println("Browser launch failed; copy Teacher URL into Edge:", er)
		}
	}
	srv := http.Server{Handler: http.HandlerFunc(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 240 * time.Second, IdleTimeout: 60 * time.Second}
	fmt.Println(srv.Serve(ln))
}
