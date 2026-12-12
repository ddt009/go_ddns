package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigMissingFileCreatesDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.Nodes == nil {
		t.Error("expected initialized Nodes map")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("expected config file to be created: %v", err)
	}
}

func TestConfigSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	in := Config{
		Password: "$2a$10$somehash",
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main":  {AccessKeyID: "AKID-main", AccessKeySecret: "SK-main", Region: "cn-hangzhou", RootDomain: "example.com"},
				"other": {AccessKeyID: "AKID-other", AccessKeySecret: "SK-other", Region: "cn-beijing", RootDomain: "example.org"},
			},
		},
		Nodes: map[string]Node{
			"host1": {
				Account:   "aliyun.main",
				DomainsV6: []string{"www.example.com"},
				DomainsV4: []string{"nas.example.com"},
				Password:  "p",
			},
			"host2": {
				Account:   "aliyun.other",
				DomainsV6: []string{"nas.example.org", "example.org"},
				Password:  "p2",
			},
		},
		BasePath: "/ddns/",
		MaxCount: 99,
	}

	if err := saveConfig(path, in); err != nil {
		t.Fatalf("saveConfig() error = %v", err)
	}
	out, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}

	if out.Password != in.Password {
		t.Errorf("Password = %q, want %q", out.Password, in.Password)
	}
	if out.BasePath != in.BasePath {
		t.Errorf("BasePath = %q, want %q", out.BasePath, in.BasePath)
	}
	if out.MaxCount != in.MaxCount {
		t.Errorf("MaxCount = %d, want %d", out.MaxCount, in.MaxCount)
	}
	acc, ok := out.Accounts["aliyun"]["main"]
	if !ok {
		t.Fatal("expected account aliyun.main")
	}
	if acc != (Account{AccessKeyID: "AKID-main", AccessKeySecret: "SK-main", Region: "cn-hangzhou", RootDomain: "example.com"}) {
		t.Errorf("unexpected Account: %+v", acc)
	}
	h, ok := out.Nodes["host1"]
	if !ok {
		t.Fatal("expected node host1")
	}
	if h.Account != "aliyun.main" || h.Password != "p" {
		t.Errorf("unexpected Node: %+v", h)
	}
	if len(h.DomainsV6) != 1 || h.DomainsV6[0] != "www.example.com" {
		t.Errorf("unexpected DomainsV6: %v", h.DomainsV6)
	}
	if len(h.DomainsV4) != 1 || h.DomainsV4[0] != "nas.example.com" {
		t.Errorf("unexpected DomainsV4: %v", h.DomainsV4)
	}
	h2, ok := out.Nodes["host2"]
	if !ok {
		t.Fatal("expected node host2")
	}
	if h2.Account != "aliyun.other" || h2.Password != "p2" {
		t.Errorf("unexpected Node: %+v", h2)
	}
	if len(h2.DomainsV6) != 2 || h2.DomainsV6[0] != "nas.example.org" || h2.DomainsV6[1] != "example.org" {
		t.Errorf("unexpected DomainsV6: %v", h2.DomainsV6)
	}
	if len(h2.DomainsV4) != 0 {
		t.Errorf("unexpected DomainsV4: %v", h2.DomainsV4)
	}
}

func TestSplitDomainEntry(t *testing.T) {
	cases := []struct {
		name       string
		entry      string
		rootDomain string
		wantName   string
		wantRR     string
		wantOK     bool
	}{
		{"subdomain", "www.example.com", "example.com", "example.com", "www", true},
		{"multi-level subdomain", "a.b.example.com", "example.com", "example.com", "a.b", true},
		{"root record", "example.com", "example.com", "example.com", "@", true},
		{"case insensitive", "WWW.Example.COM", "example.com", "example.com", "www", true},
		{"root case insensitive", "Example.COM", "example.com", "example.com", "@", true},
		{"whitespace trimmed", " www.example.com ", "example.com", "example.com", "www", true},
		{"different root", "www.other.com", "example.com", "", "", false},
		{"suffix is not a match", "notexample.com", "example.com", "", "", false},
		{"empty root domain", "www.example.com", "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, rr, ok := splitDomainEntry(tc.entry, tc.rootDomain)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if name != tc.wantName || rr != tc.wantRR {
				t.Errorf("got (%q, %q), want (%q, %q)", name, rr, tc.wantName, tc.wantRR)
			}
		})
	}
}

func TestLoadConfigInvalidToml(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[[[\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := loadConfig(path); err == nil {
		t.Error("expected error for invalid TOML")
	}
}

// TestLoadConfigRejectsRemovedDomainsField verifies that configs still using
// the removed "Domains" field fail loudly instead of silently doing nothing.
func TestLoadConfigRejectsRemovedDomainsField(t *testing.T) {
	content := `max_count = 99

[nodes]
  [nodes.host1]
    Account = "aliyun.main"
    Domains = ["www.example.com"]
    Password = "p"
`
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := loadConfig(path)
	if err == nil {
		t.Fatal("expected error for removed Domains field")
	}
	if !strings.Contains(err.Error(), "Domains") {
		t.Errorf("error should mention the removed field, got: %v", err)
	}
}

// plaintextConfig 构造带明文凭据的配置内容（模拟用户手写的配置）。
const plaintextConfig = `password = ""
base_path = ""
max_count = 99

[accounts]
  [accounts.aliyun.main]
    AccessKeyID = "AKID-plain"
    AccessKeySecret = "SK-plain"
    Region = "cn-hangzhou"
    RootDomain = "example.com"

[nodes]
  [nodes.host1]
    Account = "aliyun.main"
    DomainsV6 = ["www.example.com"]
    Password = "node-pass"
`

func TestLoadConfigUpgradesPlaintextSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(plaintextConfig), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	// 内存中必须是明文
	if cfg.Accounts["aliyun"]["main"].AccessKeyID != "AKID-plain" || cfg.Accounts["aliyun"]["main"].AccessKeySecret != "SK-plain" {
		t.Errorf("expected plaintext credentials in memory, got %+v", cfg.Accounts["aliyun"]["main"])
	}
	if cfg.Nodes["host1"].Password != "node-pass" {
		t.Errorf("expected plaintext node password in memory, got %q", cfg.Nodes["host1"].Password)
	}

	// 文件必须已重写为密文，且不含任何明文凭据
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	for _, secret := range []string{"AKID-plain", "SK-plain", "node-pass"} {
		if strings.Contains(raw, secret) {
			t.Errorf("config file still contains plaintext %q:\n%s", secret, raw)
		}
	}
	if !strings.Contains(raw, encPrefix) {
		t.Errorf("config file does not contain any encrypted value:\n%s", raw)
	}

	// 再次加载：应解出同样的明文，且不再重写文件（内容不变）
	before := raw
	cfg2, err := loadConfig(path)
	if err != nil {
		t.Fatalf("second loadConfig() error = %v", err)
	}
	if cfg2.Accounts["aliyun"]["main"].AccessKeyID != "AKID-plain" {
		t.Errorf("second load: AccessKeyID = %q", cfg2.Accounts["aliyun"]["main"].AccessKeyID)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != before {
		t.Error("config file was rewritten even though all credentials were already encrypted")
	}
}

func TestSaveConfigEncryptsCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	in := Config{
		Password: "$2a$10$bcryptadminhash", // 顶层 bcrypt 密码不加密
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "AKID-x", AccessKeySecret: "SK-x", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
		Nodes: map[string]Node{
			"host1": {Account: "aliyun.main", DomainsV6: []string{"www.example.com"}, Password: "p"},
		},
		BasePath: "/ddns/",
		MaxCount: 99,
	}

	if err := saveConfig(path, in); err != nil {
		t.Fatalf("saveConfig() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(data)
	for _, secret := range []string{"AKID-x", "SK-x", `"p"`} {
		if strings.Contains(raw, secret) {
			t.Errorf("saved file contains plaintext %q:\n%s", secret, raw)
		}
	}
	// bcrypt 管理员密码保持原样（单向哈希，无需也不应加密）
	if !strings.Contains(raw, "$2a$10$bcryptadminhash") {
		t.Errorf("bcrypt admin password was altered:\n%s", raw)
	}
	// 传入的 cfg 不应被修改（saveConfig 内部用副本加密）
	if in.Accounts["aliyun"]["main"].AccessKeyID != "AKID-x" || in.Nodes["host1"].Password != "p" {
		t.Error("saveConfig modified the caller's Config")
	}
}

// TestResolveAccount 覆盖点号路径引用解析的各种情形。
func TestResolveAccount(t *testing.T) {
	cfg := Config{
		Accounts: map[string]map[string]Account{
			"aliyun": {
				"main": {AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			},
		},
	}
	cases := []struct {
		name     string
		ref      string
		wantAcc  Account
		wantProv string
		wantOK   bool
	}{
		{
			name: "valid reference", ref: "aliyun.main",
			wantAcc:  Account{AccessKeyID: "id", AccessKeySecret: "sec", Region: "cn-hangzhou", RootDomain: "example.com"},
			wantProv: "aliyun", wantOK: true,
		},
		{name: "unknown provider", ref: "dnspod.main", wantOK: false},
		{name: "unknown account name", ref: "aliyun.ghost", wantOK: false},
		{name: "missing provider", ref: "main", wantOK: false},
		{name: "missing name", ref: "aliyun.", wantOK: false},
		{name: "leading dot", ref: ".main", wantOK: false},
		{name: "empty reference", ref: "", wantOK: false},
		{name: "dots in account name split at first dot", ref: "aliyun.a.b", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc, provider, ok := cfg.resolveAccount(tc.ref)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if provider != tc.wantProv {
				t.Errorf("provider = %q, want %q", provider, tc.wantProv)
			}
			if acc != tc.wantAcc {
				t.Errorf("acc = %+v, want %+v", acc, tc.wantAcc)
			}
		})
	}
}

func TestLoadConfigCorruptedSecretFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := strings.Replace(plaintextConfig, "SK-plain", encPrefix+"ABCD1234|invalid!!base64", 1)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := loadConfig(path); err == nil {
		t.Error("expected error for corrupted encrypted value")
	}
}

func TestLoadConfigEmptySecretsNotUpgraded(t *testing.T) {
	// 全空凭据的默认配置不应触发"明文升级"重写
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "password = \"\"\nmax_count = 99\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.MaxCount != 99 {
		t.Errorf("MaxCount = %d, want 99", cfg.MaxCount)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Errorf("config file was rewritten despite having no credentials:\n%s", data)
	}
}
