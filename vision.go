package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

func visionAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "仅支持 POST")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var x M
	if json.NewDecoder(r.Body).Decode(&x) != nil {
		fail(w, 400, "图片过大或格式无效")
		return
	}
	if str(x["code"]) != selfCode {
		fail(w, 403, "请输入教师提供的自学AI访问码")
		return
	}
	data := str(x["image"])
	const prefix = "data:image/jpeg;base64,"
	if !strings.HasPrefix(data, prefix) {
		fail(w, 400, "仅支持压缩JPEG图片")
		return
	}
	b, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(data, prefix))
	if e != nil || len(b) < 3 || len(b) > 1<<20 || b[0] != 255 || b[1] != 216 {
		fail(w, 400, "JPEG图片格式错误或超过1MB")
		return
	}
	c := visionAIConfig()
	if c == nil {
		fail(w, 503, "教师尚未配置支持图像输入的AI模型")
		return
	}
	selfMu.Lock()
	if selfCount >= 100 || time.Since(selfLast) < 3*time.Second {
		selfMu.Unlock()
		fail(w, 429, "请求额度已满或请求过快")
		return
	}
	selfCount++
	selfLast = time.Now()
	selfMu.Unlock()
	t, e := callMessages(c, []M{{"role": "system", "content": "你是教材资料提取助手。仅转录图片中可辨认的教材目录、标题、概念与文字。按原文顺序输出，不补写看不清的内容，无法辨认处标记[不清晰]，不要自行生成课本知识。"}, {"role": "user", "content": []M{{"type": "text", "text": "请提取这张授权教材目录或学习资料图片的可读文字，供学生核对。"}, {"type": "image_url", "image_url": M{"url": data}}}}})
	if e != nil {
		fail(w, 502, "图像模型调用失败，请确认模型支持图像输入；可手动录入。"+e.Error())
		return
	}
	write(w, 200, M{"text": t})
}
