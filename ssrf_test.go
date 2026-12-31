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
		// 0.0.0.0/8 整段永不放行：Linux 视为本机，0.0.0.1 不能绕过回环拦截
		{trusted, "0.0.0.1:5000", false},
		{trusted, "0.1.2.3:80", false},
		{ctx, "0.0.0.1:5000", false},
	}
	for _, c := range cases {
		err := dialControl(c.ctx, "tcp", c.addr, nil)
		if (err == nil) != c.want {
			t.Errorf("%s err=%v want allowed=%v", c.addr, err, c.want)
		}
	}
}

// 0/8 即使白名单显式放行或 ALLOW_PRIVATE_NETWORK 打开也不能放行
func TestDialControlZeroSlash8AlwaysBlocked(t *testing.T) {
	oldTargets, oldAllow := privateTargets, allowPrivateNetwork
	defer func() { privateTargets, allowPrivateNetwork = oldTargets, oldAllow }()
	privateTargets = parsePrivateTargets("0.0.0.1")
	allowPrivateNetwork = true
	for _, addr := range []string{"0.0.0.0:5000", "0.0.0.1:5000", "0.255.255.254:80"} {
		if err := dialControl(context.Background(), "tcp", addr, nil); err == nil {
			t.Errorf("%s 应永不放行", addr)
		}
	}
	for _, ip := range []string{"0.0.0.0", "0.0.0.1", "0.255.255.254"} {
		if !isAlwaysBlockedIP(net.ParseIP(ip)) {
			t.Errorf("%s 应属永不放行段", ip)
		}
	}
}
