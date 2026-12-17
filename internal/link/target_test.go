package link

import (
	"errors"
	"testing"
)

func TestNewRefusesInternalTargets(t *testing.T) {
	for _, target := range []string{
		"http://localhost:6060/metrics", "http://LOCALHOST.", "http://app.localhost", "http://printer.local",
		"http://metadata.google.internal", "http://127.0.0.1", "http://127.0.0.1.", "http://10.0.0.1",
		"http://172.16.5.5", "http://192.168.1.1/admin", "http://169.254.169.254/latest/meta-data",
		"http://0.0.0.0", "http://0.1.2.3", "http://100.64.0.1", "http://255.255.255.255", "http://224.0.0.1",
		"http://[::1]:8080", "http://[fe80::1]", "http://[fd00::1]", "http://[::ffff:127.0.0.1]",
		"http://127.1", "http://2130706433", "http://0x7f000001", "http://0x7f.0x1", "http://0177.0.0.1",
		"http://user@127.0.0.1",
	} {
		if _, err := New(1, target); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("New(%q) = %v, want ErrInternalTarget", target, err)
		}
	}
}

func TestNewAcceptsPublicTargets(t *testing.T) {
	for _, target := range []string{
		"https://go.dev", "https://example.com.", "http://8.8.8.8", "http://100.128.0.1", "http://172.32.0.1",
		"http://[2606:4700:4700::1111]", "https://localhost.example.com", "https://1.example.com",
		"https://example.com/?next=http://127.0.0.1",
	} {
		if _, err := New(1, target); err != nil {
			t.Errorf("New(%q) = %v", target, err)
		}
	}
}
