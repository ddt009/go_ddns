package main

import (
	"sort"
	"sync"
	"time"
)

const (
	// recordTTL is how long a reported record stays valid.
	recordTTL = 24 * time.Hour
	// maxHostLen and maxIPv6Len are the accepted input length limits.
	maxHostLen = 16
	maxIPv6Len = 39
)

// Record is a single reported IPv6/IPv4 binding for a host.
type Record struct {
	Host string `json:"host"`
	IPv6 string `json:"ipv6"`
	IPv4 string `json:"ipv4"`
	At   int64  `json:"at"`
}

// Cache is an in-memory TTL cache of records keyed by host.
type Cache struct {
	mu      sync.Mutex
	records map[string]Record
}

// NewCache creates an empty Cache.
func NewCache() *Cache {
	return &Cache{records: make(map[string]Record)}
}

// Get returns the record for host, if present.
func (c *Cache) Get(host string) (Record, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.records[host]
	return rec, ok
}

// Set stores a record for host with the current timestamp.
func (c *Cache) Set(host, ipv6, ipv4 string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records[host] = Record{Host: host, IPv6: ipv6, IPv4: ipv4, At: time.Now().Unix()}
}

// Len returns the number of cached records (including expired ones).
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.records)
}

// Cleanup removes records older than recordTTL.
func (c *Cache) Cleanup(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for host, rec := range c.records {
		if now.Sub(time.Unix(rec.At, 0)) > recordTTL {
			delete(c.records, host)
		}
	}
}

// List returns the non-expired records sorted by timestamp descending.
func (c *Cache) List(now time.Time) []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Record
	for _, rec := range c.records {
		if now.Sub(time.Unix(rec.At, 0)) <= recordTTL {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
}
