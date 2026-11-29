package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectoryLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	a, e := lockDirectory(p)
	if e != nil {
		t.Fatal(e)
	}
	b, e := lockDirectory(p)
	if e == nil {
		b()
		a()
		t.Fatal("second instance accepted")
	}
	a()
	c, e := lockDirectory(p)
	if e != nil {
		t.Fatal(e)
	}
	c()
}
func TestTeacherAccessHint(t *testing.T) {
	r := httptest.NewRequest("GET", "/teacher", nil)
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Teacher URL") {
		t.Fatal(w.Code, w.Body.String())
	}
}
