package publichttp

import (
	"errors"
	"net"
	"testing"
)

func TestPublicWebIPClassification(t *testing.T) {
	for _, address := range []string{"8.8.8.8", "2606:4700:4700::1111", "64:ff9b::808:808"} {
		if !isPublicIP(net.ParseIP(address)) {
			t.Errorf("public address rejected: %s", address)
		}
	}
	for _, address := range []string{
		"100.64.0.1", "192.0.2.1", "198.18.0.1", "203.0.113.1", "240.0.0.1",
		"100::1", "2001:db8::1", "3fff::1", "5f00::1", "fec0::1", "64:ff9b::7f00:1",
	} {
		if isPublicIP(net.ParseIP(address)) {
			t.Errorf("non-public address accepted: %s", address)
		}
	}
}

func TestParseURLPolicy(t *testing.T) {
	for _, raw := range []string{
		"https://localhost./image.png",
		"https://sub.localhost../image.png",
		"https://[fe80::1%25eth0]/image.png",
		"https://[2606:4700:4700::1111%25eth0]/image.png",
		"https://[64:ff9b::7f00:1]/image.png",
		"http://8.8.8.8/image.png",
	} {
		if _, err := HTTPSOnly.ParseURL(raw); !errors.Is(err, ErrURLNotAllowed) {
			t.Errorf("HTTPSOnly.ParseURL(%q) error = %v", raw, err)
		}
	}
	if _, err := HTTPSOnly.ParseURL("https://[64:ff9b::808:808]/image.png"); err != nil {
		t.Errorf("valid public NAT64 URL rejected: %v", err)
	}
}
