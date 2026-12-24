package utils

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"testing"
)

func TestDecryptExplicitKey(t *testing.T) {
	const key = "0123456789abcdef"
	const iv = "abcdef0123456789"
	plain := []byte("/user/info")
	block, _ := aes.NewCipher([]byte(key))
	n := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append([]byte(nil), plain...)
	for i := 0; i < n; i++ {
		padded = append(padded, byte(n))
	}
	cipher.NewCBCEncrypter(block, []byte(iv)).CryptBlocks(padded, padded)
	got, err := Decrypt(base64.StdEncoding.EncodeToString(padded), key, iv)
	if err != nil || got != string(plain) {
		t.Fatalf("%q %v", got, err)
	}
	if _, err = Decrypt("invalid", key, iv); err == nil {
		t.Fatal("invalid ciphertext accepted")
	}
}

func FuzzDecrypt(f *testing.F) {
	f.Add("AA==", "0123456789abcdef", "abcdef0123456789")
	f.Add("", "", "")
	f.Fuzz(func(t *testing.T, encoded, key, iv string) { _, _ = Decrypt(encoded, key, iv) })
}
