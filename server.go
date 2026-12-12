package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"go_ddns/aliddns"
	"golang.org/x/crypto/bcrypt"
)

// DNSUpdater updates a DNS record; *aliddns.DNSManager satisfies it.
type DNSUpdater interface {
	ManageSubDomain(domainName, subDomain, recordType, recordValue string) error
}

// ManagerFactory creates a DNSUpdater for the given Aliyun credentials.
type ManagerFactory func(region, accessKeyID, accessKeySecret string) (DNSUpdater, error)

// aliyunManagerFactory is the production ManagerFactory backed by the Aliyun SDK.
func aliyunManagerFactory(region, accessKeyID, accessKeySecret string) (DNSUpdater, error) {
	return aliddns.NewDNSManager(region, accessKeyID, accessKeySecret)
}

// Server holds the HTTP handlers and the state they share.
type Server struct {
	cfgPath    string
	mu         sync.Mutex // guards cfg writes (admin password initialization)
	cfg        Config
	cache      *Cache
	basePath   string // normalized route prefix, always like "/x/" or "/"
	newManager ManagerFactory
}

// NewServer creates a Server. basePath is normalized (empty becomes "/").
func NewServer(cfgPath string, cfg Config, basePath string, newManager ManagerFactory) *Server {
	return &Server{
		cfgPath:    cfgPath,
		cfg:        cfg,
		cache:      NewCache(),
		basePath:   normalizeBasePath(basePath),
		newManager: newManager,
	}
}

// BasePath returns the normalized route prefix.
func (s *Server) BasePath() string { return s.basePath }

// normalizeBasePath ensures p has leading and trailing slashes; empty becomes "/".
func normalizeBasePath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p = p + "/"
	}
	return p
}

// RegisterRoutes registers the HTTP routes on mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc(s.basePath, s.handleBase)
	mux.HandleFunc(s.basePath+"list", s.handleList)
}

// matchesBasePath reports whether path is exactly the base path (with or
// without the trailing slash).
func (s *Server) matchesBasePath(path string) bool {
	trimmed := strings.TrimSuffix(s.basePath, "/")
	return path == s.basePath || (trimmed != "" && path == trimmed)
}

// handleBase serves the base path: POST reports data, everything else shows
// the client IP.
func (s *Server) handleBase(w http.ResponseWriter, r *http.Request) {
	if !s.matchesBasePath(r.URL.Path) {
		return
	}
	if r.Method == http.MethodPost {
		s.handlePost(w, r)
		return
	}
	_, _ = fmt.Fprint(w, getClientIP(r))
}

// handleList serves the list path: GET shows the password form, POST lists
// the cached records.
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleListGet(w)
	case http.MethodPost:
		s.handleListPost(w, r)
	}
}

// handleListGet renders the password submission form.
func (s *Server) handleListGet(w http.ResponseWriter) {
	html := fmt.Sprintf(`<html><body>
    <form action="%slist" method="post">
        Password: <input type="password" name="password">
        <input type="submit" value="Submit">
    </form>
    </body></html>`, s.basePath)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(html))
}

// handleListPost lists cached records when the password is correct,
// otherwise answers with the client IP.
func (s *Server) handleListPost(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	password := r.FormValue("password")

	if !s.checkPassword(password) {
		_, _ = fmt.Fprint(w, getClientIP(r))
		return
	}

	records := s.cache.List(time.Now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	html := "<html><body><table border='1'><tr><th>Host</th><th>IPv6</th><th>IPv4</th><th>Timestamp (UTC+8)</th></tr>"
	for _, rec := range records {
		timestamp := time.Unix(rec.At, 0).In(time.FixedZone("UTC+8", 8*3600)).Format("2006-01-02 15:04:05")
		html += fmt.Sprintf("<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>", rec.Host, rec.IPv6, rec.IPv4, timestamp)
	}
	html += "</table></body></html>"
	_, _ = w.Write([]byte(html))
}

// handlePost accepts IPv6 reports as JSON or form data and updates Aliyun DNS
// when the host is configured. Invalid input and unchanged values are
// rejected silently (HTTP 200, empty body) — this is intentional so that
// reporters get no useful feedback.
func (s *Server) handlePost(w http.ResponseWriter, r *http.Request) {
	ipv4 := getClientIP(r)
	var host, ipv6, pass string

	if r.Header.Get("Content-Type") == "application/json" {
		var data map[string]string
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			http.Error(w, "Invalid JSON data", http.StatusBadRequest)
			return
		}
		host, ipv6, pass = data["host"], data["ipv6"], data["p"]
	} else {
		_ = r.ParseForm()
		host, ipv6, pass = r.FormValue("host"), r.FormValue("ipv6"), r.FormValue("p")
	}

	if len(host) > maxHostLen || len(ipv6) > maxIPv6Len {
		return
	}

	s.cache.Cleanup(time.Now())

	record, exists := s.cache.Get(host)
	if exists && record.IPv4 == ipv4 && record.IPv6 == ipv6 {
		return // no change
	}

	s.mu.Lock()
	node, found := s.cfg.Nodes[host]
	maxCount := s.cfg.MaxCount
	s.mu.Unlock()

	if found {
		if subtle.ConstantTimeCompare([]byte(node.Password), []byte(pass)) != 1 {
			return
		}
		if node.Account == "" {
			// Not cached on purpose: after the config is fixed, the next
			// report must still trigger the DNS update.
			log.Printf("Node %q has no Account reference in [nodes.%s]", host, host)
			return
		}
		account, provider, accountOK := s.cfg.resolveAccount(node.Account)
		if !accountOK {
			// Not cached on purpose: after the account reference is fixed,
			// the next report must still trigger the DNS update.
			log.Printf("Account %q referenced by node %q not found in [accounts] (expected \"provider.name\", e.g. \"aliyun.main\")", node.Account, host)
			return
		}
		if provider != aliyunProvider {
			// Not cached on purpose, same reason as above.
			log.Printf("Unsupported DNS provider %q referenced by node %q (only %q is supported)", provider, host, aliyunProvider)
			return
		}
		s.cache.Set(host, ipv6, ipv4)
		for _, domain := range node.DomainsV6 {
			go s.updateAliyunDNS(account, domain, "AAAA", ipv6)
		}
		if len(node.DomainsV4) > 0 {
			if publicIPv4(ipv4) {
				for _, domain := range node.DomainsV4 {
					go s.updateAliyunDNS(account, domain, "A", ipv4)
				}
			} else {
				// The host is already cached; only this A-record update is
				// skipped. A later report with a usable IPv4 triggers it.
				log.Printf("Node %q requests A records but the detected IPv4 %q is not a usable public address; skipping A update", host, ipv4)
			}
		}
	} else if int64(s.cache.Len()) < maxCount {
		s.cache.Set(host, ipv6, ipv4)
	}
}

// updateAliyunDNS updates one DNS record for one configured domain entry:
// recordType is "AAAA" (value = reported IPv6) or "A" (value = detected IPv4).
// domain is a full hostname (e.g. "www.example.com") resolved against the
// account's RootDomain.
func (s *Server) updateAliyunDNS(account Account, domain, recordType, value string) {
	log.Printf("Calling Aliyun API to update %s record for %s to %s\n", recordType, domain, value)

	// Split into the Aliyun API's (domainName, RR) pair before creating the
	// manager, so misconfigured entries fail fast without an SDK client.
	domainName, rr, ok := splitDomainEntry(domain, account.RootDomain)
	if !ok {
		log.Printf("Domain entry %q does not match account root domain %q (expected a hostname under it, or the root domain itself)", domain, account.RootDomain)
		return
	}

	manager, err := s.newManager(account.Region, account.AccessKeyID, account.AccessKeySecret)
	if err != nil {
		log.Printf("Failed to create DNS manager: %v", err)
		return
	}

	if err := manager.ManageSubDomain(domainName, rr, recordType, value); err != nil {
		log.Printf("Error: %v", err)
	}
}

// checkPassword verifies password against the admin password. On first use
// (no password configured yet) it initializes the admin password from this
// submission and persists it to the config file.
func (s *Server) checkPassword(password string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cfg.Password == "" {
		hash, err := hashPassword(password)
		if err != nil {
			log.Printf("Failed to hash password: %v", err)
			return false
		}
		s.cfg.Password = hash
		if err := s.saveConfig(); err != nil {
			log.Printf("Failed to save configuration file: %v", err)
		} else {
			log.Println("Password set and saved to configuration file")
		}
		return true
	}

	return bcrypt.CompareHashAndPassword([]byte(s.cfg.Password), []byte(password)) == nil
}

// saveConfig persists the current config to the config file.
func (s *Server) saveConfig() error {
	return saveConfig(s.cfgPath, s.cfg)
}

// hashPassword bcrypt-hashes password.
func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// publicIPv4 reports whether ip is a usable public IPv4 address for DNS
// registration: it must parse as IPv4 and must not be private (RFC 1918),
// loopback, link-local, unspecified, multicast, or carrier-grade NAT
// (RFC 6598 100.64.0.0/10). Registering any of those in public DNS would be
// useless — they are not reachable from the Internet.
func publicIPv4(ip string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	ip4 := parsed.To4()
	if ip4 == nil {
		return false // IPv6 or invalid
	}
	if parsed.IsPrivate() || parsed.IsLoopback() || parsed.IsLinkLocalUnicast() ||
		parsed.IsUnspecified() || parsed.IsMulticast() {
		return false
	}
	// 100.64.0.0/10 — carrier-grade NAT, not publicly reachable
	if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return false
	}
	return true
}

// getClientIP extracts the client IP, honoring reverse-proxy headers.
func getClientIP(r *http.Request) string {
	// 1. 检查 X-Forwarded-For 头部
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		// X-Forwarded-For 可能包含多个 IP，用逗号分隔，取第一个有效 IP
		ips := strings.Split(forwarded, ",")
		for _, ip := range ips {
			ip = strings.TrimSpace(ip)
			if parsed := net.ParseIP(ip); parsed != nil {
				return parsed.String()
			}
		}
	}

	// 2. 检查 X-Real-IP 头部
	if realIP := r.Header.Get("X-Real-IP"); realIP != "" {
		if parsed := net.ParseIP(realIP); parsed != nil {
			return parsed.String()
		}
	}

	// 3. 使用 RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if parsed := net.ParseIP(host); parsed != nil {
			return parsed.String()
		}
	}

	// 如果无法解析任何有效 IP，返回空字符串
	return ""
}
