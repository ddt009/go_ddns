package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// Account holds DNS provider account credentials that can be shared between
// nodes. AccessKeyID/AccessKeySecret are stored encrypted in the config file
// and decrypted to plaintext at load time (see secret.go).
type Account struct {
	AccessKeyID     string `toml:"AccessKeyID"`
	AccessKeySecret string `toml:"AccessKeySecret"`
	Region          string `toml:"Region"`
	// RootDomain is the account's root domain (e.g. "example.com").
	// DomainsV6/DomainsV4 entries are resolved against it; see splitDomainEntry.
	RootDomain string `toml:"RootDomain"`
}

// Node structure for per-node DNS configuration: one entry per client that
// reports its IPv6 address (the POST "host" field is the node key).
type Node struct {
	// Account references an account in Config.Accounts using a dotted
	// "provider.name" path (e.g. "aliyun.main"); required.
	Account string `toml:"Account"`
	// DomainsV6 lists full hostnames whose AAAA records are updated with
	// the reported IPv6 address, e.g. "www.example.com". An entry equal to
	// the account's RootDomain updates the root record (@).
	DomainsV6 []string `toml:"DomainsV6"`
	// DomainsV4 lists full hostnames whose A records are updated with the
	// server-detected client IPv4 (X-Forwarded-For → X-Real-IP →
	// RemoteAddr). Same entry rules as DomainsV6; skipped (with a log)
	// when the detected IPv4 is not a usable public address.
	DomainsV4 []string `toml:"DomainsV4"`
	// Password authorizes DNS updates: compared (constant-time) against the
	// POST "p" field. Stored encrypted in the config file, decrypted to
	// plaintext at load time (see secret.go).
	Password string `toml:"Password"`
}

// aliyunProvider is the only DNS provider currently implemented. Node
// Account references with any other provider are rejected at report time.
const aliyunProvider = "aliyun"

// splitDomainEntry splits a DomainsV6/DomainsV4 entry (a full hostname) into
// the Aliyun API's (domainName, RR) pair. The entry must equal rootDomain
// (yielding the root record, RR "@") or be a subdomain of it; comparison is
// case-insensitive and surrounding whitespace is trimmed. ok is false when
// rootDomain is empty or the entry does not belong to it.
func splitDomainEntry(entry, rootDomain string) (domainName, rr string, ok bool) {
	if rootDomain == "" {
		return "", "", false
	}
	entry = strings.ToLower(strings.TrimSpace(entry))
	root := strings.ToLower(strings.TrimSpace(rootDomain))
	switch {
	case entry == root:
		return root, "@", true
	case strings.HasSuffix(entry, "."+root):
		return root, strings.TrimSuffix(entry, "."+root), true
	default:
		return "", "", false
	}
}

// Config structure for configuration file
type Config struct {
	Password string `toml:"password" json:"password,omitempty"`
	// Accounts maps DNS provider (e.g. "aliyun") to account name to
	// credentials: [accounts.<provider>.<name>].
	Accounts map[string]map[string]Account `toml:"accounts" json:"accounts,omitempty"`
	// Nodes maps the node key (the POST "host" field) to its DNS
	// configuration: [nodes.<host>].
	Nodes    map[string]Node `toml:"nodes" json:"nodes,omitempty"`
	BasePath string          `toml:"base_path" json:"base_path,omitempty"`
	MaxCount int64           `toml:"max_count" json:"max_count,omitempty"`
}

// resolveAccount resolves a dotted account reference ("provider.name", e.g.
// "aliyun.main") against Config.Accounts. The provider part is returned as
// well so the caller can check it against the supported providers. ok is
// false when the reference is malformed (missing or empty provider/name) or
// the account does not exist.
func (c Config) resolveAccount(ref string) (acc Account, provider string, ok bool) {
	sep := strings.IndexByte(ref, '.')
	if sep <= 0 || sep == len(ref)-1 {
		return Account{}, "", false
	}
	provider, name := ref[:sep], ref[sep+1:]
	acc, ok = c.Accounts[provider][name]
	return acc, provider, ok
}

// defaultConfigFile is the config path, relative to the working directory.
const defaultConfigFile = "config.toml"

// loadConfig reads the config from path. If the file does not exist, a new
// default config is created and saved.
//
// Credential fields (account AccessKeyID/AccessKeySecret, per-host Password)
// are resolved at load time: enc:-prefixed values are decrypted to plaintext
// in memory, so the rest of the program always sees plaintext. If any
// non-empty plaintext credential is found, the file is rewritten with
// ciphertext immediately (invariant: the file only ever contains ciphertext,
// memory only ever contains plaintext). A decryption failure aborts loading.
func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		log.Printf("Configuration file does not exist, creating a new one: %s\n", path)
		cfg := Config{
			Accounts: make(map[string]map[string]Account),
			Nodes:    make(map[string]Node),
		}
		return cfg, saveConfig(path, cfg)
	}
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return Config{}, err
	}
	// The old "Domains" field was split into DomainsV6/DomainsV4. Detect its
	// presence (inside [nodes.*] or anywhere else) and fail loudly instead of
	// silently performing no DNS updates at all.
	for _, k := range md.Keys() {
		if len(k) > 0 && k[len(k)-1] == "Domains" {
			return Config{}, fmt.Errorf("config uses the removed \"Domains\" field (at %s); split it into DomainsV6 (AAAA) and DomainsV4 (A) under the node", k)
		}
	}
	needsUpgrade, err := decryptConfigSecrets(&cfg)
	if err != nil {
		return Config{}, err
	}
	if needsUpgrade {
		if err := saveConfig(path, cfg); err != nil {
			return Config{}, err
		}
		log.Printf("Plaintext credentials found, config file rewritten with encrypted values: %s", path)
	}
	return cfg, nil
}

// saveConfig writes cfg to path as TOML. Credential fields are encrypted
// before writing (the in-memory cfg is left untouched), so the config file
// never contains plaintext credentials — including on write-backs triggered
// by the admin password initialization in POST /list.
func saveConfig(path string, cfg Config) error {
	encrypted, err := encryptConfigSecrets(cfg)
	if err != nil {
		return err
	}
	data, err := toml.Marshal(encrypted)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

// decryptConfigSecrets resolves enc:-prefixed credential fields in cfg to
// plaintext in place. It returns true if any non-empty plaintext credential
// was found, meaning the config file should be rewritten with ciphertext.
func decryptConfigSecrets(cfg *Config) (needsUpgrade bool, err error) {
	for provider, accounts := range cfg.Accounts {
		for name, acc := range accounts {
			upID, err := resolveSecretField(&acc.AccessKeyID)
			if err != nil {
				return false, fmt.Errorf("account %s.%s AccessKeyID: %w", provider, name, err)
			}
			upSecret, err := resolveSecretField(&acc.AccessKeySecret)
			if err != nil {
				return false, fmt.Errorf("account %s.%s AccessKeySecret: %w", provider, name, err)
			}
			needsUpgrade = needsUpgrade || upID || upSecret
			accounts[name] = acc
		}
		cfg.Accounts[provider] = accounts
	}
	for node, n := range cfg.Nodes {
		up, err := resolveSecretField(&n.Password)
		if err != nil {
			return false, fmt.Errorf("node %q Password: %w", node, err)
		}
		needsUpgrade = needsUpgrade || up
		cfg.Nodes[node] = n
	}
	return needsUpgrade, nil
}

// resolveSecretField decrypts a single credential field in place if it
// carries the enc: prefix. It reports whether the value was plaintext
// (non-empty, no prefix) and the file needs upgrading. Empty values are
// skipped (they carry no secret).
func resolveSecretField(field *string) (needsUpgrade bool, err error) {
	v := *field
	if v == "" {
		return false, nil
	}
	if !isEncryptedSecret(v) {
		return true, nil
	}
	plain, err := decryptSecret(v)
	if err != nil {
		return false, err
	}
	*field = plain
	return false, nil
}

// encryptConfigSecrets returns a copy of cfg with all non-empty credential
// fields encrypted. Non-secret fields (Region, RootDomain, the bcrypt admin
// password, BasePath, MaxCount) are copied unchanged. The caller's cfg is
// not modified.
func encryptConfigSecrets(cfg Config) (Config, error) {
	out := cfg
	if cfg.Accounts != nil {
		out.Accounts = make(map[string]map[string]Account, len(cfg.Accounts))
		for provider, accounts := range cfg.Accounts {
			out.Accounts[provider] = make(map[string]Account, len(accounts))
			for name, acc := range accounts {
				if acc.AccessKeyID != "" {
					enc, err := encryptSecret(acc.AccessKeyID)
					if err != nil {
						return Config{}, fmt.Errorf("account %s.%s AccessKeyID: %w", provider, name, err)
					}
					acc.AccessKeyID = enc
				}
				if acc.AccessKeySecret != "" {
					enc, err := encryptSecret(acc.AccessKeySecret)
					if err != nil {
						return Config{}, fmt.Errorf("account %s.%s AccessKeySecret: %w", provider, name, err)
					}
					acc.AccessKeySecret = enc
				}
				out.Accounts[provider][name] = acc
			}
		}
	}
	if cfg.Nodes != nil {
		out.Nodes = make(map[string]Node, len(cfg.Nodes))
		for node, n := range cfg.Nodes {
			if n.Password != "" {
				enc, err := encryptSecret(n.Password)
				if err != nil {
					return Config{}, fmt.Errorf("node %q Password: %w", node, err)
				}
				n.Password = enc
			}
			out.Nodes[node] = n
		}
	}
	return out, nil
}
