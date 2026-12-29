package main

import (
	"testing"
	"time"
)

func TestContainerIdentity(t *testing.T) {
	for _, s := range []struct {
		uid, gid, mask string
		want           identity
	}{
		{"99", "100", "0002", identity{99, 100, 2}},
		{"1234", "1235", "027", identity{1234, 1235, 0027}},
		{"1001", "1002", "0077", identity{1001, 1002, 0077}},
	} {
		got, err := parseIdentity(s.uid, s.gid, s.mask)
		if err != nil || got != s.want {
			t.Errorf("parsed %v, %v", got, err)
		}
	}
	for _, bad := range [][3]string{
		{"0", "100", "002"}, {"99", "0", "002"}, {"", "100", "002"}, {"-1", "100", "002"},
		{"4294967295", "100", "002"}, {"99", "users", "002"}, {"99", "100", "008"},
		{"99", "100", "0700"}, {"99", "100", "2"}, {"99", "100", ""}, {"99", "100", "00002"},
	} {
		if _, err := parseIdentity(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestContainerZone(t *testing.T) {
	// This path uses the embedded database on a scratch image.
	for _, zone := range []string{"Etc/UTC", "Etc/GMT+3"} {
		if loc, err := time.LoadLocation(zone); err != nil || loc.String() != zone {
			t.Errorf("timezone %q: %v", zone, err)
		}
	}
	// Invalid IDs must be rejected before changing process credentials.
	t.Setenv("PUID", "0")
	if _, err := startContainer(); err == nil {
		t.Fatal("accepted root")
	}
}
