package main

import (
	"strings"
	"syscall"
	"unicode/utf16"
)

func lockDirectory(path string) (func(), error) {
	p, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return nil, e
	}
	h, e := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return nil, e
	}
	return func() { syscall.CloseHandle(h) }, nil
}

func registryDWord(h syscall.Handle, name string) uint32 {
	p, e := syscall.UTF16PtrFromString(name)
	if e != nil {
		return 0
	}
	buf := make([]byte, 4)
	size, kind := uint32(len(buf)), uint32(0)
	if syscall.RegQueryValueEx(h, p, nil, &kind, &buf[0], &size) != nil || kind != 4 || size != 4 {
		return 0
	}
	return uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24
}

func registryString(h syscall.Handle, name string) string {
	p, e := syscall.UTF16PtrFromString(name)
	if e != nil {
		return ""
	}
	buf := make([]byte, 4096)
	size, kind := uint32(len(buf)), uint32(0)
	if syscall.RegQueryValueEx(h, p, nil, &kind, &buf[0], &size) != nil || (kind != 1 && kind != 2) || size < 2 {
		return ""
	}
	words := make([]uint16, int(size)/2)
	for i := range words {
		words[i] = uint16(buf[i*2]) | uint16(buf[i*2+1])<<8
	}
	return strings.TrimRight(string(utf16.Decode(words)), "\x00")
}

func systemProxy() string {
	path, e := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	if e != nil {
		return ""
	}
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_QUERY_VALUE, &h) != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)
	if registryDWord(h, "ProxyEnable") == 0 {
		return ""
	}
	return normalizeSystemProxy(registryString(h, "ProxyServer"))
}
