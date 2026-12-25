package config

import "testing"

func TestHasBroadPrivateTrustedProxies(t *testing.T) {
	for _, raw := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "fc00::/7"} {
		if !HasBroadPrivateTrustedProxies(Config{TrustedProxies: []string{raw}}) {
			t.Fatalf("%s should be considered broad private proxy trust", raw)
		}
	}
	for _, raw := range []string{"10.0.0.1", "10.0.0.0/32", "192.168.1.0/24", "203.0.113.0/24"} {
		if HasBroadPrivateTrustedProxies(Config{TrustedProxies: []string{raw}}) {
			t.Fatalf("%s should remain narrow", raw)
		}
	}
}
