package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

var archiveMu sync.Mutex

func archiveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "仅支持 POST")
		return
	}
	var x M
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if json.NewDecoder(r.Body).Decode(&x) != nil {
		fail(w, 400, "学习档案无效或超过2MB")
		return
	}
	archiveMu.Lock()
	defer archiveMu.Unlock()
	act := str(x["action"])
	secret := str(x["secret"])
	if act == "create" {
		secret = token()
	} else {
		raw, e := hex.DecodeString(secret)
		if e != nil || len(raw) != 24 {
			fail(w, 400, "恢复密钥格式不正确")
			return
		}
	}
	sum := sha256.Sum256([]byte(secret))
	dir := filepath.Join(filepath.Dir(file), "study-archives")
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
	if act == "load" {
		b, e := os.ReadFile(path)
		if os.IsNotExist(e) {
			b, e = os.ReadFile(path + ".bak")
		}
		if e != nil {
			fail(w, 404, "未找到学习档案，请核对恢复密钥")
			return
		}
		var y M
		if json.Unmarshal(b, &y) != nil {
			fail(w, 500, "档案损坏，请使用本地备份")
			return
		}
		write(w, 200, y)
		return
	}
	if act != "create" && act != "save" {
		fail(w, 400, "未知操作")
		return
	}
	books, ok := x["books"].([]any)
	if !ok || len(books) > 100 {
		fail(w, 400, "书架格式错误或超过100本")
		return
	}
	for _, v := range books {
		b := obj(v)
		if b == nil || str(b["id"]) == "" || str(b["title"]) == "" {
			fail(w, 400, "书架数据无效")
			return
		}
	}
	rev := 1
	if act == "save" {
		b, e := os.ReadFile(path)
		if os.IsNotExist(e) {
			b, e = os.ReadFile(path + ".bak")
		}
		if e != nil {
			fail(w, 404, "档案不存在")
			return
		}
		var old M
		if json.Unmarshal(b, &old) != nil {
			fail(w, 500, "档案损坏")
			return
		}
		if num(x["revision"]) != num(old["revision"]) {
			fail(w, 409, "其他设备已更新，请先恢复最新档案，或导出本机备份")
			return
		}
		rev = num(old["revision"]) + 1
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		fail(w, 500, "无法创建学习档案目录")
		return
	}
	out := M{"books": books, "revision": rev}
	b, e := json.Marshal(out)
	if e != nil || len(b) > 2<<20 {
		fail(w, 400, "档案过大")
		return
	}
	if e = archiveWrite(path, b); e != nil {
		fail(w, 500, "档案保存失败，请检查程序目录写入权限")
		return
	}
	write(w, 200, M{"secret": secret, "revision": rev})
}
func archiveWrite(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".study-*")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	c := f.Close()
	if e == nil {
		e = c
	}
	if e != nil {
		return e
	}
	bak := path + ".bak"
	if _, e = os.Stat(path); e == nil {
		_ = os.Remove(bak)
		if e = os.Rename(path, bak); e != nil {
			return e
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if e = os.Rename(tmp, path); e != nil {
		_ = os.Rename(bak, path)
		return fmt.Errorf("replace: %w", e)
	}
	_ = os.Remove(bak)
	return nil
}
