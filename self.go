package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed self.html
var selfPage []byte

//go:embed catalog.json
var catalogJSON []byte

type catalogItem struct {
	Name      string `json:"name"`
	Stage     string `json:"stage"`
	Subject   string `json:"subject"`
	Type      string `json:"type"`
	Publisher string `json:"publisher"`
	Version   string `json:"version"`
	Author    string `json:"author"`
	Note      string `json:"note"`
}

var catalogItems []catalogItem
var catalogStages, catalogSubjects []string

func init() {
	var f struct {
		Items []catalogItem `json:"items"`
	}
	if json.Unmarshal(catalogJSON, &f) != nil {
		return
	}
	catalogItems = f.Items
	for _, stage := range []string{"小学", "初中", "高中", "大学及以上"} {
		for _, it := range catalogItems {
			if it.Stage == stage {
				catalogStages = append(catalogStages, stage)
				break
			}
		}
	}
	seen := map[string]bool{}
	for _, it := range catalogItems {
		if it.Subject != "" && !seen[it.Subject] {
			seen[it.Subject] = true
			catalogSubjects = append(catalogSubjects, it.Subject)
		}
	}
}

func normalizeCatalogText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer(" ", "", "\u00b7", "", "•", "", "-", "", "－", "").Replace(s)
	return strings.ReplaceAll(s, "五三", "53")
}

// catalogAPI serves the built-in textbook/catalog search. It is read-only and
// public because it only contains bibliographic information.
func catalogAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		fail(w, 405, "仅支持 GET")
		return
	}
	if r.URL.Query().Get("meta") == "1" {
		write(w, 200, M{"items": []catalogItem{}, "total": 0, "stages": catalogStages, "subjects": catalogSubjects})
		return
	}
	q := normalizeCatalogText(r.URL.Query().Get("q"))
	stage := strings.TrimSpace(r.URL.Query().Get("stage"))
	subject := strings.TrimSpace(r.URL.Query().Get("subject"))
	items := make([]catalogItem, 0, 24)
	total := 0
	for _, it := range catalogItems {
		if stage != "" && it.Stage != stage {
			continue
		}
		if subject != "" && it.Subject != subject {
			continue
		}
		if q != "" {
			hay := normalizeCatalogText(it.Name + " " + it.Subject + " " + it.Type + " " + it.Publisher + " " + it.Author + " " + it.Note)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		total++
		if len(items) < 24 {
			items = append(items, it)
		}
	}
	write(w, 200, M{"items": items, "total": total, "stages": catalogStages, "subjects": catalogSubjects})
}

var selfCode string
var selfMu sync.Mutex
var selfCount int
var selfLast time.Time

func isbnOK(s string) bool {
	if len(s) != 13 || !(strings.HasPrefix(s, "978") || strings.HasPrefix(s, "979")) {
		return false
	}
	sum := 0
	for i, c := range s {
		if c < '0' || c > '9' {
			return false
		}
		n := int(c - '0')
		if i%2 == 1 {
			n *= 3
		}
		sum += n
	}
	return sum%10 == 0
}
func htmlText(s string) string {
	return strings.TrimSpace(strings.NewReplacer("&amp;", "&", "&quot;", "\"", "&#39;", "'", "&lt;", "<", "&gt;", ">", "&nbsp;", " ").Replace(s))
}

// doubanBook reads the public book page by ISBN. It is the primary source for
// Chinese ISBNs (978-7) and a fallback for other editions.
func doubanBook(isbn string) M {
	client := externalHTTPClient(10 * time.Second)
	client.CheckRedirect = nil
	req, e := http.NewRequest("GET", "https://book.douban.com/isbn/"+isbn+"/", nil)
	if e != nil {
		return nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")
	res, e := client.Do(req)
	if e != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 512<<10))
	if e != nil {
		return nil
	}
	page := string(b)
	meta := regexp.MustCompile(`<meta[^>]+property="og:title"[^>]+content="([^"]*)"`).FindStringSubmatch(page)
	title := ""
	if len(meta) > 1 {
		title = htmlText(meta[1])
	}
	if title == "" {
		t := regexp.MustCompile(`<title>([^<]*)</title>`).FindStringSubmatch(page)
		if len(t) > 1 {
			title = strings.TrimSpace(strings.TrimSuffix(htmlText(t[1]), "(豆瓣)"))
		}
	}
	if title == "" {
		return nil
	}
	field := func(pattern string) string {
		re := regexp.MustCompile(`<span class="pl">\s*(?:` + pattern + `):?\s*</span>\s*:?\s*(?:<a[^>]*>)?([^<]+)`)
		if m := re.FindStringSubmatch(page); len(m) > 1 {
			return htmlText(m[1])
		}
		return ""
	}
	author := field("作者")
	if m := regexp.MustCompile(`(?s)<span>\s*<span class="pl">\s*作者\s*:?\s*</span>\s*:?\s*(.*?)</span>`).FindStringSubmatch(page); len(m) > 1 {
		var as []string
		for _, a := range regexp.MustCompile(`<a[^>]*>([^<]+)</a>`).FindAllStringSubmatch(m[1], -1) {
			if t := htmlText(a[1]); t != "" {
				as = append(as, t)
			}
		}
		if len(as) > 0 {
			author = strings.Join(as, "、")
		}
	}
	return M{"title": title, "author": author, "publisher": field("出版社"), "date": field("出版年|出版时间"), "source": "豆瓣读书"}
}

var tocNumbering = regexp.MustCompile(`^\s*(第[一二三四五六七八九十百零〇两\d]+[章节讲篇部课]|Chapter\s*\d+|\d+(?:\.\d+)*[.、．)）]?)\s*`)

func cleanTOCLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, " \t　·•-—_")
	s = regexp.MustCompile(`[.．·…\s]{2,}\d{1,4}$`).ReplaceAllString(s, "")
	if m := regexp.MustCompile(`^(.*[\p{Han}])\s+\d{1,4}$`).FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	s = tocNumbering.ReplaceAllString(s, "")
	return strings.TrimSpace(strings.Trim(s, "：:.-—"))
}

// tocLines turns pasted table-of-contents text into ordered chapter titles.
func tocLines(s string) []string {
	var out []string
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		line := cleanTOCLine(ln)
		r := []rune(line)
		if len(r) < 2 || len(r) > 60 {
			continue
		}
		out = append(out, line)
		if len(out) >= 30 {
			break
		}
	}
	return out
}

// alignUnitsToTOC rebuilds AI units in the exact order of the supplied book TOC,
// so the course list can never drift from the book's chapter order.
func alignUnitsToTOC(materials, raw string, minutes float64) (string, bool) {
	toc := tocLines(materials)
	if len(toc) < 3 {
		return "", false
	}
	var doc struct {
		Summary string `json:"summary"`
		Units   []struct {
			Goal    string `json:"goal"`
			Chapter int    `json:"chapter"`
		} `json:"units"`
	}
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	if json.Unmarshal([]byte(strings.TrimSpace(s)), &doc) != nil || len(doc.Units) == 0 {
		return "", false
	}
	n := len(toc)
	goals := make([]string, n)
	for _, u := range doc.Units {
		if u.Chapter >= 1 && u.Chapter <= n && goals[u.Chapter-1] == "" {
			goals[u.Chapter-1] = strings.TrimSpace(u.Goal)
		}
	}
	for i, u := range doc.Units {
		if i < n && goals[i] == "" {
			goals[i] = strings.TrimSpace(u.Goal)
		}
	}
	type unit struct {
		Title   string  `json:"title"`
		Goal    string  `json:"goal"`
		Minutes float64 `json:"minutes"`
		Basis   string  `json:"basis"`
	}
	m := minutes
	if m <= 0 || m > 180 {
		m = 30
	}
	units := make([]unit, 0, n)
	for i, t := range toc {
		g := goals[i]
		if g == "" {
			g = "掌握本章核心概念，并完成一次自测。"
		}
		units = append(units, unit{Title: t, Goal: g, Minutes: m, Basis: "教材目录"})
	}
	summary := strings.TrimSpace(doc.Summary)
	if summary == "" {
		summary = "课程按你录入的教材目录顺序生成。"
	}
	summary += "\n单元顺序与教材目录一致；学习目标由AI补充，请对照书本核对。"
	res, _ := json.Marshal(M{"summary": summary, "units": units})
	return string(res), true
}

type resourceItem struct {
	Title    string `json:"title"`
	Cover    string `json:"cover"`
	URL      string `json:"url"`
	Duration string `json:"duration"`
	Author   string `json:"author"`
	Play     string `json:"play"`
	Source   string `json:"source"`
}

var (
	resourceMu    sync.Mutex
	resourceCache = map[string]resourceCached{}
)

type resourceCached struct {
	at    time.Time
	items []resourceItem
}

var htmlTag = regexp.MustCompile(`<[^>]+>`)

// bilibiliSearch proxies the public web search API. The browser cannot call it
// directly because of CORS and its referer requirement.
func bilibiliSearch(keyword string) []resourceItem {
	c := externalHTTPClient(12 * time.Second)
	u := "https://api.bilibili.com/x/web-interface/search/type?search_type=video&page=1&keyword=" + url.QueryEscape(keyword)
	req, e := http.NewRequest("GET", u, nil)
	if e != nil {
		return nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")
	req.Header.Set("Referer", "https://www.bilibili.com/")
	res, e := c.Do(req)
	if e != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			Result []struct {
				Title    string `json:"title"`
				Pic      string `json:"pic"`
				Arcurl   string `json:"arcurl"`
				Duration string `json:"duration"`
				Author   string `json:"author"`
				Play     int    `json:"play"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body) != nil || body.Code != 0 {
		return nil
	}
	out := make([]resourceItem, 0, 6)
	for _, v := range body.Data.Result {
		title := strings.TrimSpace(htmlTag.ReplaceAllString(v.Title, ""))
		if title == "" || v.Arcurl == "" {
			continue
		}
		cover := v.Pic
		if strings.HasPrefix(cover, "//") {
			cover = "https:" + cover
		}
		if strings.Contains(cover, "hdslb.com") && !strings.Contains(cover, "@") {
			cover += "@480w_270h_1c"
		}
		play := ""
		if v.Play >= 10000 {
			play = fmt.Sprintf("%.1f万播放", float64(v.Play)/10000)
		} else if v.Play > 0 {
			play = fmt.Sprintf("%d播放", v.Play)
		}
		out = append(out, resourceItem{Title: title, Cover: cover, URL: "https:" + strings.TrimPrefix(strings.TrimPrefix(v.Arcurl, "https:"), "http:"), Duration: v.Duration, Author: v.Author, Play: play, Source: "B站"})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func resourcesAPI(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	subject := strings.TrimSpace(r.URL.Query().Get("subject"))
	keyword := strings.TrimSpace(q)
	subject = strings.TrimSpace(subject)
	if len([]rune(keyword)) < 2 {
		keyword = subject
	}
	if len([]rune(keyword)) < 2 {
		fail(w, 400, "缺少搜索关键词")
		return
	}
	if len([]rune(keyword)) > 60 {
		keyword = string([]rune(keyword)[:60])
	}
	resourceMu.Lock()
	hit, ok := resourceCache[keyword]
	resourceMu.Unlock()
	if ok && time.Since(hit.at) < 10*time.Minute {
		write(w, 200, M{"items": hit.items, "cached": true})
		return
	}
	items := bilibiliSearch(keyword)
	if len(items) == 0 && subject != "" && subject != keyword {
		items = bilibiliSearch(subject)
	}
	resourceMu.Lock()
	if len(resourceCache) > 200 {
		resourceCache = map[string]resourceCached{}
	}
	resourceCache[keyword] = resourceCached{at: time.Now(), items: items}
	resourceMu.Unlock()
	write(w, 200, M{"items": items})
}

func selfAPI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/catalog" {
		catalogAPI(w, r)
		return
	}
	if r.URL.Path == "/api/resources" {
		if r.Method != "GET" {
			fail(w, 405, "仅支持 GET")
			return
		}
		resourcesAPI(w, r)
		return
	}
	if r.Method != "POST" {
		fail(w, 405, "仅支持 POST")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var x M
	if json.NewDecoder(r.Body).Decode(&x) != nil {
		fail(w, 400, "输入无效")
		return
	}
	switch r.URL.Path {
	case "/api/book":
		s := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(str(x["isbn"])), "-", ""), " ", "")
		if !isbnOK(s) {
			fail(w, 400, "请输入有效的13位ISBN")
			return
		}
		c := externalHTTPClient(10 * time.Second)
		get := func(u string) M {
			req, e := http.NewRequest("GET", u, nil)
			if e != nil {
				return nil
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")
			res, e := c.Do(req)
			if e != nil {
				return nil
			}
			defer res.Body.Close()
			var z M
			if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&z) != nil {
				return nil
			}
			return z
		}
		names := func(a any) string {
			var n []string
			for _, v := range arr(a) {
				n = append(n, str(obj(v)["name"]))
			}
			return strings.Join(n, "、")
		}
		var openJSON, googleJSON M
		tryOpen := func() M {
			openJSON = get("https://openlibrary.org/api/books?bibkeys=" + url.QueryEscape("ISBN:"+s) + "&format=json&jscmd=data")
			b := obj(openJSON["ISBN:"+s])
			if b == nil || str(b["title"]) == "" {
				return nil
			}
			var toc []string
			for _, v := range arr(b["table_of_contents"]) {
				if t := str(obj(v)["title"]); t != "" {
					toc = append(toc, t)
				}
			}
			return M{"title": str(b["title"]), "author": names(b["authors"]), "publisher": names(b["publishers"]), "date": str(b["publish_date"]), "source": "Open Library", "toc": strings.Join(toc, "\n")}
		}
		tryGoogle := func() M {
			googleJSON = get("https://www.googleapis.com/books/v1/volumes?q=" + url.QueryEscape("isbn:"+s) + "&maxResults=10")
			items := arr(googleJSON["items"])
			pick := func(strict bool) M {
				for _, v := range items {
					i := obj(obj(v)["volumeInfo"])
					if str(i["title"]) == "" {
						continue
					}
					if strict {
						hit := false
						for _, id := range arr(i["industryIdentifiers"]) {
							if str(obj(id)["identifier"]) == s {
								hit = true
							}
						}
						if !hit {
							continue
						}
					}
					var aa []string
					for _, a := range arr(i["authors"]) {
						aa = append(aa, str(a))
					}
					return M{"title": str(i["title"]), "author": strings.Join(aa, "、"), "publisher": str(i["publisher"]), "date": str(i["publishedDate"]), "source": "Google Books", "description": str(i["description"])}
				}
				return nil
			}
			if r := pick(true); r != nil {
				return r
			}
			// Google matched the ISBN query but did not echo the identifier; accept a lone result.
			if len(items) == 1 {
				if r := pick(false); r != nil {
					return r
				}
			}
			return nil
		}
		tryDouban := func() M { return doubanBook(s) }
		// Chinese ISBNs (978-7) usually have better metadata on Douban; look there
		// first so titles/authors come back in Chinese instead of pinyin.
		order := []func() M{tryOpen, tryGoogle, tryDouban}
		if strings.HasPrefix(s, "9787") {
			order = []func() M{tryDouban, tryOpen, tryGoogle}
		}
		for _, try := range order {
			if r := try(); r != nil {
				write(w, 200, r)
				return
			}
		}
		if openJSON == nil && googleJSON == nil {
			fail(w, 502, "书目服务连接失败，可手动录入")
			return
		}
		fail(w, 404, "公开书目未返回该ISBN，请手动确认书名及版本")
	case "/api/self-ai":
		if str(x["code"]) != selfCode {
			fail(w, 403, "请输入教师提供的本次自学AI访问码")
			return
		}
		action := str(x["action"])
		prompts := map[string]string{
			"units": "你是学科学习规划助手。根据用户提供的 title（教材名）、subject（学科）、materials（教材目录或资料）、level、goal、minutes 制定学习路线。" +
				"用简体中文输出，只返回一个 JSON 对象，不要输出 Markdown 代码块或任何解释。结构：{\"summary\":\"课程总说明\",\"units\":[{\"title\":\"单元主题\",\"goal\":\"本单元目标\",\"minutes\":60,\"basis\":\"依据\"}]}。" +
				"硬性要求：1) 内容必须围绕该教材的实际主题与学科，禁止假设用户在学汉语或语言；2) units 8 到 16 项，按由浅入深排序；3) 每项 minutes 等于用户提供的每日学习分钟数；" +
				"4) 若提供了 materials，basis 必须写明取自其中哪个章节或条目；若为空，basis 写“通用建议”，且 summary 必须说明未提供教材目录、不能保证与具体版本一致；5) 不得虚构教材章节或原文；6) 结合 recent 中的错题调整后续单元重点。",
			"plan":   "你是学科学习规划助手。根据用户提供的教材、学科、目标与每日时长制定自学计划：按周列出目标、每日安排、自测方式与调整规则。用简体中文输出纯文本，不使用 Markdown 表格。只能依据用户提供的目录或资料；未提供目录时须明确标注为通用建议，不得虚构教材章节。",
			"lesson": "你是学科辅导老师。围绕用户指定的教材与主题讲一节课：核心概念、推导或脉络、两个例题及解析、三道练习。用简体中文，层次清楚。严格区分“用户提供的资料内容”和“一般知识”，不得假称引用教材原文。",
			"quiz":   "你是命题老师。根据用户提供的教材、目录与主题出 3 至 5 道单选题，必须贴合该教材的学科内容。只返回 JSON 数组，不要 Markdown 代码块。每项结构：{\"q\":\"题干\",\"o\":[\"选项\"],\"a\":正确选项索引(从0开始),\"why\":\"解析\",\"topic\":\"知识点\"}。选项必须互不相同，答案唯一，不得虚构教材原文。",
			"ask":    "你是学科辅导老师。回答学生关于指定教材与主题的问题：先给结论，再分步骤解释，最后给出可自查的小练习。用简体中文。信息不足时明确说明不确定，不得虚构教材原文或页码。",
		}
		p := prompts[action]
		if p == "" {
			fail(w, 400, "未知任务")
			return
		}
		payload := obj(x["payload"])
		if payload == nil {
			fail(w, 400, "缺少学习资料")
			return
		}
		b, _ := json.Marshal(payload)
		if len(b) > 24000 {
			fail(w, 400, "资料过长，请精简至约8000个汉字以内")
			return
		}
		clip := func(s string, n int) string {
			r := []rune(strings.TrimSpace(s))
			if len(r) > n {
				return string(r[:n])
			}
			return string(r)
		}
		// Small local models often ignore nested JSON fields, so key facts are repeated in the system prompt.
		ctx := fmt.Sprintf("【必须遵守】本次任务只针对教材《%s》，学科为「%s」。所有单元、讲解和题目都必须属于「%s」这一学科，并围绕这本书的实际内容；禁止出现其他学科（例如物理、化学、生物、实验）的内容。每日学习 %d 分钟。当前章节/主题：%s。", clip(str(payload["title"]), 80), clip(str(payload["subject"]), 40), clip(str(payload["subject"]), 40), num(payload["minutes"]), clip(str(payload["topic"]), 60))
		if strings.TrimSpace(str(payload["materials"])) == "" {
			ctx += "用户未提供教材目录，只能依据该书所属学科的一般知识给建议，并在 summary 中说明。"
		} else if action == "units" {
			ctx += "用户已提供教材目录：必须严格按目录顺序，每个目录条目对应一个单元，不得合并、跳过或调序，并为每个单元写明 chapter（目录行号，从1开始）。"
		}
		c := textAIConfig()
		if c == nil {
			fail(w, 503, "教师尚未配置AI接口")
			return
		}
		selfMu.Lock()
		if selfCount >= 100 || time.Since(selfLast) < 3*time.Second {
			selfMu.Unlock()
			fail(w, 429, "本次服务自学请求额度已满或请求过快")
			return
		}
		selfCount++
		selfLast = time.Now()
		selfMu.Unlock()
		t, e := callAI(c, ctx+"\n\n"+p, payload)
		if e != nil {
			fail(w, 502, e.Error())
			return
		}
		if action == "units" {
			if aligned, ok := alignUnitsToTOC(str(payload["materials"]), t, float64(num(payload["minutes"]))); ok {
				t = aligned
			}
		}
		write(w, 200, M{"text": t})
	default:
		fail(w, 404, fmt.Sprint("未知接口"))
	}
}
