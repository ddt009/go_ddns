package main

import (
	"strings"
	"testing"
)

func TestEncryptSecretRoundTrip(t *testing.T) {
	cases := []string{
		"abc",
		"", // 空字符串也可加密/解密
		"LTAI5tSomeRealisticAccessKeyID",
		"p@ss:word|with|pipes",
		"含中文和符号的密码!",
		strings.Repeat("x", 1000),
	}
	for _, plain := range cases {
		enc, err := encryptSecret(plain)
		if err != nil {
			t.Fatalf("encryptSecret(%q) error = %v", plain, err)
		}
		got, err := decryptSecret(enc)
		if err != nil {
			t.Fatalf("decryptSecret(%q) error = %v", enc, err)
		}
		if got != plain {
			t.Errorf("round trip: got %q, want %q", got, plain)
		}
	}
}

func TestEncryptSecretFormat(t *testing.T) {
	enc, err := encryptSecret("secret-value")
	if err != nil {
		t.Fatalf("encryptSecret() error = %v", err)
	}
	if !isEncryptedSecret(enc) {
		t.Fatalf("encrypted value missing prefix: %q", enc)
	}
	rest := enc[len(encPrefix):]
	sep := strings.IndexByte(rest, '|')
	if sep < 0 {
		t.Fatalf("encrypted value missing separator: %q", enc)
	}
	tag := rest[:sep]
	if !validSecretTag(tag) {
		t.Errorf("invalid tag %q", tag)
	}
	// 密文部分不应再含分隔符
	if strings.ContainsRune(rest[sep+1:], '|') {
		t.Errorf("payload contains extra separator: %q", enc)
	}
}

func TestEncryptSecretSamePlaintextDifferentCiphertext(t *testing.T) {
	const plain = "same-plaintext"
	a, err := encryptSecret(plain)
	if err != nil {
		t.Fatalf("encryptSecret() error = %v", err)
	}
	b, err := encryptSecret(plain)
	if err != nil {
		t.Fatalf("encryptSecret() error = %v", err)
	}
	if a == b {
		t.Error("encrypting the same plaintext twice produced identical ciphertext (tag/nonce not random)")
	}
	for _, enc := range []string{a, b} {
		got, err := decryptSecret(enc)
		if err != nil {
			t.Fatalf("decryptSecret() error = %v", err)
		}
		if got != plain {
			t.Errorf("got %q, want %q", got, plain)
		}
	}
}

func TestDecryptSecretErrors(t *testing.T) {
	valid, err := encryptSecret("target")
	if err != nil {
		t.Fatalf("encryptSecret() error = %v", err)
	}

	cases := []struct {
		name  string
		value string
	}{
		{"no prefix", "plaintext-value"},
		{"empty", ""},
		{"missing separator", encPrefix + "ABCD1234payload"},
		{"invalid tag charset", encPrefix + "ABCD-234|AAAA"},
		{"tag too short", encPrefix + "ABCD|AAAA"},
		{"invalid base64", encPrefix + "ABCD1234|not base64!!"},
		{"truncated ciphertext", valid[:len(valid)-10]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decryptSecret(tc.value); err == nil {
				t.Errorf("expected error for %q", tc.value)
			}
		})
	}

	t.Run("corrupted payload", func(t *testing.T) {
		// 翻转密文末字节（GCM tag 区域）应导致认证失败
		b := []byte(valid)
		b[len(b)-1] ^= 0xFF
		if _, err := decryptSecret(string(b)); err == nil {
			t.Error("expected error for corrupted ciphertext")
		}
	})
}

func TestIsEncryptedSecret(t *testing.T) {
	enc, err := encryptSecret("x")
	if err != nil {
		t.Fatalf("encryptSecret() error = %v", err)
	}
	cases := map[string]bool{
		enc:                   true,
		"":                    false,
		"plain":               false,
		"encx":                false,
		"Enc:ABCD1234|AAAA":   false, // 前缀大小写敏感
		"prefix enc:ABCD1234": false, // 前缀必须在开头
	}
	for v, want := range cases {
		if got := isEncryptedSecret(v); got != want {
			t.Errorf("isEncryptedSecret(%q) = %v, want %v", v, got, want)
		}
	}
}
