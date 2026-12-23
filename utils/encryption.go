package utils

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"encoding/base64"
	"errors"

	"EZ-Encrypt-Middleware/config"
)

// Decryption preserves the existing nested Base64 and raw UTF-8 key/IV protocol.
func Decryption(str, iv string) (string, error) {
	invalid := errors.New("invalid encrypted path")
	if config.AppConfig == nil || len(config.AppConfig.AESKey) != aes.BlockSize || len(iv) != aes.BlockSize {
		return "", invalid
	}
	data, err := base64.StdEncoding.DecodeString(str)
	if err != nil || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return "", invalid
	}
	block, err := aes.NewCipher([]byte(config.AppConfig.AESKey))
	if err != nil {
		return "", invalid
	}
	cipher.NewCBCDecrypter(block, []byte(iv)).CryptBlocks(data, data)
	n := int(data[len(data)-1])
	valid := subtle.ConstantTimeLessOrEq(1, n) & subtle.ConstantTimeLessOrEq(n, aes.BlockSize)
	for i := 1; i <= aes.BlockSize; i++ {
		check := subtle.ConstantTimeLessOrEq(i, n)
		valid &= 1 ^ (check & (1 ^ subtle.ConstantTimeByteEq(data[len(data)-i], byte(n))))
	}
	if valid != 1 {
		return "", invalid
	}
	return string(data[:len(data)-n]), nil
}
