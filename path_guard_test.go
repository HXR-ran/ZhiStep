package main

import (
	"net"
	"testing"
)

func TestLANIPv4(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"192.168.1.10", true},
		{"10.0.0.5", true},
		{"172.20.3.4", true},
		{"100.141.249.76", true},
		{"100.64.0.1", true},
		{"100.128.0.1", true},
		{"127.0.0.1", false},
		{"169.254.3.4", false},
		{"8.8.8.8", true},
	}
	for _, tc := range cases {
		if got := lanIPv4(net.ParseIP(tc.ip)); got != tc.want {
			t.Errorf("lanIPv4(%s)=%v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestIsCDrivePath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\知阶课堂`, true},
		{`c:\Users\User\Downloads`, true},
		{`\\?\C:\Apps\ZhiJie`, true},
		{`D:\知阶课堂`, false},
		{`E:\Apps\ZhiJie`, false},
		{`\\server\share\ZhiJie`, false},
	}
	for _, tc := range cases {
		if got := isCDrivePath(tc.path); got != tc.want {
			t.Errorf("isCDrivePath(%q)=%v, want %v", tc.path, got, tc.want)
		}
	}
}
