package main

import (
	"context"
	"net"
	"testing"
)

func TestPrivateTargetAllowlist(t *testing.T) {
	privateTargets = parsePrivateTargets("192.168.1.10:8080,192.168.1.0/24:554,10.0.0.5")
	cases := []struct {
		ip, port string
		want     bool
	}{
		{"192.168.1.10", "8080", true},
		{"192.168.1.10", "5000", false},
		{"192.168.1.99", "554", true},
		{"192.168.1.99", "8080", false},
		{"10.0.0.5", "1234", true},
		{"10.0.0.6", "1234", false},
	}
	for _, c := range cases {
		if got := privateTargetAllowed(net.ParseIP(c.ip), c.port); got != c.want {
			t.Errorf("%s:%s allowed=%v want %v", c.ip, c.port, got, c.want)
		}
	}
}

func TestDialControl(t *testing.T) {
	privateTargets = parsePrivateTargets("192.168.1.10:8080")
	allowPrivateNetwork = false
	ctx := context.Background()
	trusted := withTrustedSource(ctx)
	cases := []struct {
		ctx  context.Context
		addr string
		want bool // 是否放行
	}{
		{ctx, "8.8.8.8:443", true},
		{ctx, "192.168.1.10:8080", true},
		{ctx, "192.168.1.10:5000", false},
		{ctx, "192.168.1.11:8080", false},
		{trusted, "192.168.1.11:8080", true},
		{trusted, "127.0.0.1:5000", false},
		{trusted, "169.254.169.254:80", false},
		{ctx, "127.0.0.1:8080", false},
	}
	for _, c := range cases {
		err := dialControl(c.ctx, "tcp", c.addr, nil)
		if (err == nil) != c.want {
			t.Errorf("%s err=%v want allowed=%v", c.addr, err, c.want)
		}
	}
}
