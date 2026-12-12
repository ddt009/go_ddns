package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// Account holds Aliyun account credentials that can be shared between hosts.
// AccessKeyID/AccessKeySecret are stored encrypted in the config file and
// decrypted to plaintext at load time (see secret.go).
type Account struct {
	AccessKeyID     string `toml:"AccessKeyID"`
	AccessKeySecret string `toml:"AccessKeySecret"`
	Region          string `toml:"Region"`
	// RootDomain is the account's root domain (e.g. "example.com").
	// Domains entries are resolved against it; see splitDomainEntry.
	RootDomain string `toml:"RootDomain"`
}

// AliyunHost structure for per-host Aliyun DNS configuration.
type AliyunHost struct {
	// Account references a name in Config.Accounts (required).
	Account string `toml:"Account"`
	// Domains lists full hostnames to update, e.g. "www.example.com".
	// An entry equal to the account's RootDomain updates the root record (@).
	Domains []string `toml:"Domains"`
	// Password authorizes DNS updates: compared (constant-time) against the
	// POST "p" field. Stored encrypted in the config file, decrypted to
	// plaintext at load time (see secret.go).
	Password string `toml:"Password"`
}

// splitDomainEntry splits a Domains entry (a full hostname) into the Aliyun
// API's (domainName, RR) pair. The entry must equal rootDomain (yielding the
// root record, RR "@") or be a subdomain of it; comparison is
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
	Password string                `toml:"password" json:"password,omitempty"`
	Accounts map[string]Account    `toml:"accounts" json:"accounts,omitempty"`
	Aliyun   map[string]AliyunHost `toml:"aliyun" json:"aliyun,omitempty"`
	BasePath string                `toml:"base_path" json:"base_path,omitempty"`
	MaxCount int64                 `toml:"max_count" json:"max_count,omitempty"`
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
		cfg := Config{Aliyun: make(map[string]AliyunHost)}
		return cfg, saveConfig(path, cfg)
	}
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return Config{}, err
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
	for name, acc := range cfg.Accounts {
		upID, err := resolveSecretField(&acc.AccessKeyID)
		if err != nil {
			return false, fmt.Errorf("account %q AccessKeyID: %w", name, err)
		}
		upSecret, err := resolveSecretField(&acc.AccessKeySecret)
		if err != nil {
			return false, fmt.Errorf("account %q AccessKeySecret: %w", name, err)
		}
		needsUpgrade = needsUpgrade || upID || upSecret
		cfg.Accounts[name] = acc
	}
	for host, h := range cfg.Aliyun {
		up, err := resolveSecretField(&h.Password)
		if err != nil {
			return false, fmt.Errorf("host %q Password: %w", host, err)
		}
		needsUpgrade = needsUpgrade || up
		cfg.Aliyun[host] = h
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
		out.Accounts = make(map[string]Account, len(cfg.Accounts))
		for name, acc := range cfg.Accounts {
			if acc.AccessKeyID != "" {
				enc, err := encryptSecret(acc.AccessKeyID)
				if err != nil {
					return Config{}, fmt.Errorf("account %q AccessKeyID: %w", name, err)
				}
				acc.AccessKeyID = enc
			}
			if acc.AccessKeySecret != "" {
				enc, err := encryptSecret(acc.AccessKeySecret)
				if err != nil {
					return Config{}, fmt.Errorf("account %q AccessKeySecret: %w", name, err)
				}
				acc.AccessKeySecret = enc
			}
			out.Accounts[name] = acc
		}
	}
	if cfg.Aliyun != nil {
		out.Aliyun = make(map[string]AliyunHost, len(cfg.Aliyun))
		for host, h := range cfg.Aliyun {
			if h.Password != "" {
				enc, err := encryptSecret(h.Password)
				if err != nil {
					return Config{}, fmt.Errorf("host %q Password: %w", host, err)
				}
				h.Password = enc
			}
			out.Aliyun[host] = h
		}
	}
	return out, nil
}
