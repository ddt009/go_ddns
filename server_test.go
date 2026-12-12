package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeManager records ManageSubDomain calls instead of touching Aliyun.
type fakeManager struct {
	mu    sync.Mutex
	calls []manageCall
	creds []credCall
}

type manageCall struct {
	domainName, subDomain, recordType, recordValue string
}

// credCall records the credentials the manager factory was created with.
type credCall struct{ region, accessKeyID, accessKeySecret string }

func (f *fakeManager) ManageSubDomain(domainName, subDomain, recordType, recordValue string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, manageCall{domainName, subDomain, recordType, recordValue})
	return nil
}

func (f *fakeManager) recordCreds(region, accessKeyID, accessKeySecret string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creds = append(f.creds, credCall{region, accessKeyID, accessKeySecret})
}

func (f *fakeManager) snapshot() []manageCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]manageCall(nil), f.calls...)
}

func (f *fakeManager) snapshotCreds() []credCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]credCall(nil), f.creds...)
}

func newTestServer(t *testing.T, cfg Config, basePath string) (*Server, *fakeManager) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	fm := &fakeManager{}
	srv := NewServer(cfgPath, cfg, basePath, func(region, accessKeyID, accessKeySecret string) (DNSUpdater, error) {
		fm.recordCreds(region, accessKeyID, accessKeySecret)
		return fm, nil
	})
	return srv, fm
}

// waitForCalls polls until fm has at least n recorded calls or the deadline passes.
func waitForCalls(t *testing.T, fm *fakeManager, n int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if len(fm.snapshot()) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d DNS calls, got %d", n, len(fm.snapshot()))
}

// waitNoCalls asserts that no new DNS calls arrive within a short window.
func waitNoCalls(t *testing.T, fm *fakeManager, want int) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	if got := len(fm.snapshot()); got != want {
		t.Errorf("DNS call count = %d, want %d", got, want)
	}
}

func newMux(srv *Server) *http.ServeMux {
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	return mux
}

func postJSON(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, srv.BasePath(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newMux(srv).ServeHTTP(rec, req)
	return rec
}

func postForm(t *testing.T, srv *Server, path string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	newMux(srv).ServeHTTP(rec, req)
	return rec
}

// postJSONWithRemote is postJSON with control over the connection's remote
// address and X-Forwarded-For header (which drive the detected client IPv4).
// httptest.NewRequest defaults RemoteAddr to 192.0.2.1:1234 — a documentation
// address that publicIPv4 treats as usable, convenient for A-record tests.
func postJSONWithRemote(t *testing.T, srv *Server, body, remoteAddr, xff string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, srv.BasePath(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	newMux(srv).ServeHTTP(rec, req)
	return rec
}

func TestNormalizeBasePath(t *testing.T) {
	cases := map[string]string{
		"":       "/",
		"ddns":   "/ddns/",
		"/ddns":  "/ddns/",
		"/ddns/": "/ddns/",
		"ddns/x": "/ddns/x/",
	}
	for in, want := range cases {
		if got := normalizeBasePath(in); got != want {
			t.Errorf("normalizeBasePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestEmptyBasePathServesRoot is a regression test: an empty base_path used
// to panic at route registration ("http: invalid pattern").
func TestEmptyBasePathServesRoot(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}}, "")

	rec := httptest.NewRecorder()
	newMux(srv).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "192.0.2.1" {
		t.Errorf("body = %q, want client IP 192.0.2.1", rec.Body.String())
	}
}

func TestBasePathRoutes(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}}, "ddns")
	if srv.BasePath() != "/ddns/" {
		t.Fatalf("BasePath() = %q, want /ddns/", srv.BasePath())
	}
	mux := newMux(srv)

	// exact base path with trailing slash
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ddns/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "192.0.2.1" {
		t.Errorf("GET /ddns/ = %d %q", rec.Code, rec.Body.String())
	}

	// base path without trailing slash: redirected or served, but not an error
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ddns", nil))
	if rec.Code >= 400 {
		t.Errorf("GET /ddns = %d, want < 400", rec.Code)
	}

	// other paths under the prefix: empty 200
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ddns/other", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Errorf("GET /ddns/other = %d %q", rec.Code, rec.Body.String())
	}

	// list form uses the prefixed action
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ddns/list", nil))
	if !strings.Contains(rec.Body.String(), `action="/ddns/list"`) {
		t.Errorf("GET /ddns/list body = %q", rec.Body.String())
	}
}

func TestGetListFormActionRoot(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}}, "")
	rec := httptest.NewRecorder()
	newMux(srv).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/list", nil))
	if !strings.Contains(rec.Body.String(), `action="/list"`) {
		t.Errorf("GET /list body = %q", rec.Body.String())
	}
}

func TestGetClientIP(t *testing.T) {
	cases := []struct {
		name       string
		xff        string
		realIP     string
		remoteAddr string
		want       string
	}{
		{"xff first valid", "203.0.113.9, 70.41.3.18", "", "", "203.0.113.9"},
		{"xff skips invalid", "unknown, 203.0.113.9", "", "", "203.0.113.9"},
		{"real ip fallback", "", "203.0.113.5", "192.0.2.1:1234", "203.0.113.5"},
		{"remote addr fallback", "", "", "192.0.2.1:1234", "192.0.2.1"},
		{"nothing valid", "", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.realIP != "" {
				req.Header.Set("X-Real-IP", tc.realIP)
			}
			if got := getClientIP(req); got != tc.want {
				t.Errorf("getClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHandlePostValidationSilent(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}, MaxCount: 10}, "")

	// host too long (17 chars)
	rec := postJSON(t, srv, `{"host":"aaaaaaaaaaaaaaaaa","ipv6":"2001:db8::1","p":""}`)
	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Errorf("long host = %d %q", rec.Code, rec.Body.String())
	}
	// ipv6 too long (40 chars)
	rec = postJSON(t, srv, `{"host":"ok","ipv6":"2001:0db8:85a3:0000:0000:8a2e:0370:77411","p":""}`)
	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Errorf("long ipv6 = %d %q", rec.Code, rec.Body.String())
	}
	if srv.cache.Len() != 0 {
		t.Errorf("cache.Len() = %d, want 0", srv.cache.Len())
	}

	// invalid JSON -> 400
	rec = postJSON(t, srv, `not json`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid JSON = %d, want 400", rec.Code)
	}
}

func TestHandlePostNodeUpdatesDNS(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"myhost": {
				Account:   "aliyun.main",
				DomainsV6: []string{"www.example.com", "api.example.com"},
				Password:  "secret123",
			},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	rec := postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::42","p":"secret123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	waitForCalls(t, fm, 2)

	calls := fm.snapshot()
	got := map[manageCall]bool{}
	for _, c := range calls {
		got[c] = true
	}
	for _, want := range []manageCall{
		{domainName: "example.com", subDomain: "www", recordType: "AAAA", recordValue: "2001:db8::42"},
		{domainName: "example.com", subDomain: "api", recordType: "AAAA", recordValue: "2001:db8::42"},
	} {
		if !got[want] {
			t.Errorf("missing DNS call %+v in %v", want, calls)
		}
	}

	rec2, ok := srv.cache.Get("myhost")
	if !ok {
		t.Fatal("expected myhost in cache")
	}
	if rec2.IPv6 != "2001:db8::42" || rec2.IPv4 != "192.0.2.1" {
		t.Errorf("cached record = %+v", rec2)
	}

	// unchanged value: no new DNS calls
	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::42","p":"secret123"}`)
	waitNoCalls(t, fm, 2)

	// changed value with wrong password: no update, cache unchanged
	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::99","p":"wrong"}`)
	waitNoCalls(t, fm, 2)
	rec2, _ = srv.cache.Get("myhost")
	if rec2.IPv6 != "2001:db8::42" {
		t.Errorf("cache changed despite wrong password: %+v", rec2)
	}

	// changed value with correct password: updates again
	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::99","p":"secret123"}`)
	waitForCalls(t, fm, 4)
	rec2, _ = srv.cache.Get("myhost")
	if rec2.IPv6 != "2001:db8::99" {
		t.Errorf("cache = %+v, want IPv6 2001:db8::99", rec2)
	}
}

func TestHandlePostSharedAccount(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "AKID-main", AccessKeySecret: "SK-main", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"host1": {Account: "aliyun.main", DomainsV6: []string{"www.example.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"host1","ipv6":"2001:db8::1","p":"p"}`)
	waitForCalls(t, fm, 1)

	creds := fm.snapshotCreds()
	if len(creds) != 1 {
		t.Fatalf("creds count = %d, want 1", len(creds))
	}
	if want := (credCall{"cn-hangzhou", "AKID-main", "SK-main"}); creds[0] != want {
		t.Errorf("creds[0] = %+v, want %+v", creds[0], want)
	}
}

// TestHandlePostRootRecord verifies that a DomainsV6 entry equal to the
// account's RootDomain updates the root record (RR "@").
func TestHandlePostRootRecord(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"host1": {Account: "aliyun.main", DomainsV6: []string{"example.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"host1","ipv6":"2001:db8::1","p":"p"}`)
	waitForCalls(t, fm, 1)

	calls := fm.snapshot()
	want := manageCall{domainName: "example.com", subDomain: "@", recordType: "AAAA", recordValue: "2001:db8::1"}
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("calls = %v, want [%+v]", calls, want)
	}
}

func TestHandlePostNoAccountReference(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"host1": {DomainsV6: []string{"www.example.com"}, Password: "p"}, // Account missing
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"host1","ipv6":"2001:db8::1","p":"p"}`)
	waitNoCalls(t, fm, 0)

	if _, ok := srv.cache.Get("host1"); ok {
		t.Error("expected host not to be cached without an Account reference")
	}
}

func TestHandlePostMissingAccountReference(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{},
		Nodes: map[string]Node{
			"host1": {Account: "ghost", DomainsV6: []string{"www.example.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"host1","ipv6":"2001:db8::1","p":"p"}`)
	waitNoCalls(t, fm, 0)

	if _, ok := srv.cache.Get("host1"); ok {
		t.Error("expected host not to be cached when account reference is broken")
	}
}

// TestHandlePostUnsupportedProvider verifies that a node referencing a
// non-aliyun provider is rejected (logged, not cached, no DNS call).
func TestHandlePostUnsupportedProvider(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"dnspod": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"host1": {Account: "dnspod.main", DomainsV6: []string{"www.example.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"host1","ipv6":"2001:db8::1","p":"p"}`)
	waitNoCalls(t, fm, 0)

	if _, ok := srv.cache.Get("host1"); ok {
		t.Error("expected host not to be cached with an unsupported provider")
	}
}

func TestHandlePostDomainOutsideRootDomain(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"myhost": {Account: "aliyun.main", DomainsV6: []string{"www.other.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::1","p":"p"}`)
	waitNoCalls(t, fm, 0)

	if _, ok := srv.cache.Get("myhost"); !ok {
		t.Error("expected host to be cached even with a domain outside the root domain")
	}
}

// TestHandlePostARecordsWithPublicIPv4 verifies that DomainsV4 entries are
// updated with the server-detected client IPv4 (httptest default RemoteAddr
// 192.0.2.1), alongside the AAAA update from DomainsV6.
func TestHandlePostARecordsWithPublicIPv4(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"myhost": {
				Account:   "aliyun.main",
				DomainsV6: []string{"www.example.com"},
				DomainsV4: []string{"www.example.com", "nas.example.com"},
				Password:  "p",
			},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::1","p":"p"}`)
	waitForCalls(t, fm, 3)

	got := map[manageCall]bool{}
	for _, c := range fm.snapshot() {
		got[c] = true
	}
	for _, want := range []manageCall{
		{domainName: "example.com", subDomain: "www", recordType: "AAAA", recordValue: "2001:db8::1"},
		{domainName: "example.com", subDomain: "www", recordType: "A", recordValue: "192.0.2.1"},
		{domainName: "example.com", subDomain: "nas", recordType: "A", recordValue: "192.0.2.1"},
	} {
		if !got[want] {
			t.Errorf("missing DNS call %+v in %v", want, fm.snapshot())
		}
	}
}

// TestHandlePostPrivateIPv4SkipsA verifies that A-record updates are skipped
// (with the host still cached) when the detected IPv4 is not publicly usable.
func TestHandlePostPrivateIPv4SkipsA(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"myhost": {
				Account:   "aliyun.main",
				DomainsV6: []string{"www.example.com"},
				DomainsV4: []string{"www.example.com"},
				Password:  "p",
			},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	// X-Forwarded-For wins over RemoteAddr: simulate a private client IP.
	postJSONWithRemote(t, srv, `{"host":"myhost","ipv6":"2001:db8::1","p":"p"}`, "192.0.2.1:1234", "192.168.1.5")
	waitNoCalls(t, fm, 1) // only the AAAA call, no A call

	calls := fm.snapshot()
	if len(calls) != 1 || calls[0].recordType != "AAAA" {
		t.Errorf("expected exactly one AAAA call, got %v", calls)
	}
	if _, ok := srv.cache.Get("myhost"); !ok {
		t.Error("expected host to be cached even when the A update is skipped")
	}
}

// TestHandlePostIPv4OnlyChangeTriggersUpdate verifies the change detection is
// an AND: a report with the same IPv6 but a different IPv4 still re-triggers
// the DNS updates.
func TestHandlePostIPv4OnlyChangeTriggersUpdate(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"myhost": {Account: "aliyun.main", DomainsV6: []string{"www.example.com"}, DomainsV4: []string{"www.example.com"}, Password: "p"},
		},
		MaxCount: 10,
	}
	srv, fm := newTestServer(t, cfg, "")

	// First report: default RemoteAddr → IPv4 192.0.2.1 → AAAA + A.
	postJSON(t, srv, `{"host":"myhost","ipv6":"2001:db8::1","p":"p"}`)
	waitForCalls(t, fm, 2)

	// Same IPv6, different IPv4 (via X-Forwarded-For): must re-trigger both.
	postJSONWithRemote(t, srv, `{"host":"myhost","ipv6":"2001:db8::1","p":"p"}`, "192.0.2.1:1234", "203.0.113.9")
	waitForCalls(t, fm, 4)

	got := map[manageCall]bool{}
	for _, c := range fm.snapshot() {
		got[c] = true
	}
	if !got[manageCall{domainName: "example.com", subDomain: "www", recordType: "A", recordValue: "203.0.113.9"}] {
		t.Errorf("expected A record updated to the new IPv4, calls = %v", fm.snapshot())
	}
}

func TestPublicIPv4(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"203.0.113.9", true},
		{"100.128.0.1", true},      // just outside carrier-grade NAT
		{"127.0.0.1", false},       // loopback
		{"10.0.0.1", false},        // private (RFC 1918)
		{"172.16.5.5", false},      // private (RFC 1918)
		{"192.168.1.1", false},     // private (RFC 1918)
		{"169.254.1.1", false},     // link-local
		{"0.0.0.0", false},         // unspecified
		{"224.0.0.1", false},       // multicast
		{"100.64.1.1", false},      // carrier-grade NAT (RFC 6598)
		{"100.127.255.255", false}, // carrier-grade NAT upper bound
		{"2001:db8::1", false},     // IPv6, not IPv4
		{"", false},
		{"garbage", false},
	}
	for _, tc := range cases {
		if got := publicIPv4(tc.ip); got != tc.want {
			t.Errorf("publicIPv4(%q) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestHandlePostUnknownHostRespectsMaxCount(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}, MaxCount: 2}, "")

	postJSON(t, srv, `{"host":"a1","ipv6":"2001:db8::1","p":""}`)
	postJSON(t, srv, `{"host":"b2","ipv6":"2001:db8::2","p":""}`)
	if srv.cache.Len() != 2 {
		t.Fatalf("cache.Len() = %d, want 2", srv.cache.Len())
	}

	postJSON(t, srv, `{"host":"c3","ipv6":"2001:db8::3","p":""}`)
	if srv.cache.Len() != 2 {
		t.Errorf("cache.Len() = %d, want 2 (max_count reached)", srv.cache.Len())
	}
}

func TestHandlePostFormEncoded(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}, MaxCount: 10}, "")

	postForm(t, srv, srv.BasePath(), url.Values{"host": {"formhost"}, "ipv6": {"2001:db8::5"}, "p": {""}})

	rec, ok := srv.cache.Get("formhost")
	if !ok {
		t.Fatal("expected formhost in cache")
	}
	if rec.IPv6 != "2001:db8::5" {
		t.Errorf("cached record = %+v", rec)
	}
}

func TestCheckPasswordInitAndVerify(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}}, "")

	if !srv.checkPassword("admin123") {
		t.Fatal("first call should initialize the password and succeed")
	}
	if !strings.HasPrefix(srv.cfg.Password, "$2") {
		t.Errorf("expected bcrypt hash, got %q", srv.cfg.Password)
	}
	data, err := os.ReadFile(srv.cfgPath)
	if err != nil {
		t.Fatalf("config file not persisted: %v", err)
	}
	if !strings.Contains(string(data), "password = ") {
		t.Errorf("persisted config missing password: %s", data)
	}

	if srv.checkPassword("wrong") {
		t.Error("wrong password should be rejected")
	}
	if !srv.checkPassword("admin123") {
		t.Error("correct password should be accepted")
	}
}

func TestHandleListPost(t *testing.T) {
	srv, _ := newTestServer(t, Config{Nodes: map[string]Node{}}, "/ddns/")
	mux := newMux(srv)

	// first POST /list initializes the password and shows an empty table
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/ddns/list", strings.NewReader(url.Values{"password": {"admin"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "<table") {
		t.Errorf("expected table HTML, got %q", rec.Body.String())
	}

	srv.cache.Set("h1", "2001:db8::1", "1.2.3.4")

	// wrong password -> client IP
	rec = postForm(t, srv, "/ddns/list", url.Values{"password": {"wrong"}})
	if rec.Body.String() != "192.0.2.1" {
		t.Errorf("wrong password body = %q, want client IP", rec.Body.String())
	}

	// correct password -> table with cached record
	rec = postForm(t, srv, "/ddns/list", url.Values{"password": {"admin"}})
	body := rec.Body.String()
	if !strings.Contains(body, "h1") || !strings.Contains(body, "2001:db8::1") || !strings.Contains(body, "1.2.3.4") {
		t.Errorf("expected record in table, got %q", body)
	}
}
