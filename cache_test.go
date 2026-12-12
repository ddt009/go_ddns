package main

import (
	"testing"
	"time"
)

func TestCacheSetGet(t *testing.T) {
	c := NewCache()
	c.Set("h1", "2001:db8::1", "1.2.3.4")

	rec, ok := c.Get("h1")
	if !ok {
		t.Fatal("expected record for h1")
	}
	if rec.Host != "h1" || rec.IPv6 != "2001:db8::1" || rec.IPv4 != "1.2.3.4" {
		t.Errorf("unexpected record: %+v", rec)
	}
	if rec.At == 0 {
		t.Error("expected non-zero timestamp")
	}
	if c.Len() != 1 {
		t.Errorf("Len() = %d, want 1", c.Len())
	}

	if _, ok := c.Get("missing"); ok {
		t.Error("expected no record for missing host")
	}
}

func TestCacheListFiltersExpiredAndSortsDesc(t *testing.T) {
	c := NewCache()
	now := time.Now()
	c.records["expired"] = Record{Host: "expired", IPv6: "::1", IPv4: "v4", At: now.Add(-25 * time.Hour).Unix()}
	c.records["old"] = Record{Host: "old", IPv6: "::2", IPv4: "v4", At: now.Add(-2 * time.Hour).Unix()}
	c.records["new"] = Record{Host: "new", IPv6: "::3", IPv4: "v4", At: now.Add(-1 * time.Hour).Unix()}

	got := c.List(now)
	if len(got) != 2 {
		t.Fatalf("List() returned %d records, want 2 (expired filtered)", len(got))
	}
	if got[0].Host != "new" || got[1].Host != "old" {
		t.Errorf("records not sorted by At descending: %s, %s", got[0].Host, got[1].Host)
	}
}

func TestCacheCleanup(t *testing.T) {
	c := NewCache()
	now := time.Now()
	c.records["expired"] = Record{Host: "expired", At: now.Add(-25 * time.Hour).Unix()}
	c.records["fresh"] = Record{Host: "fresh", At: now.Add(-1 * time.Hour).Unix()}

	c.Cleanup(now)

	if _, ok := c.records["expired"]; ok {
		t.Error("expected expired record to be removed")
	}
	if _, ok := c.records["fresh"]; !ok {
		t.Error("expected fresh record to be kept")
	}
}
