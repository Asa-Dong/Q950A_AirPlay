package airplay2

import (
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

type ControlCipher struct {
	writeKey [32]byte
	readKey  [32]byte
	writeCtr uint64
	readCtr  uint64
}

func NewControlCipher(sharedSecret []byte) (*ControlCipher, error) {
	writeKey, err := hkdf32(sharedSecret, []byte("Control-Salt"), []byte("Control-Write-Encryption-Key"))
	if err != nil {
		return nil, err
	}
	readKey, err := hkdf32(sharedSecret, []byte("Control-Salt"), []byte("Control-Read-Encryption-Key"))
	if err != nil {
		return nil, err
	}
	return &ControlCipher{writeKey: writeKey, readKey: readKey}, nil
}

func (c *ControlCipher) Encrypt(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, errors.New("airplay2: empty control plaintext")
	}
	aead, err := chacha20poly1305.New(c.writeKey[:])
	if err != nil {
		return nil, err
	}
	const maxBlock = 0x400
	out := make([]byte, 0, len(plaintext)+32)
	for len(plaintext) > 0 {
		n := len(plaintext)
		if n > maxBlock {
			n = maxBlock
		}
		aad := make([]byte, 2)
		binary.LittleEndian.PutUint16(aad, uint16(n))
		nonce := nonceFromCounter(c.writeCtr)
		sealed := aead.Seal(nil, nonce[:], plaintext[:n], aad)
		out = append(out, aad...)
		out = append(out, sealed...)
		c.writeCtr++
		plaintext = plaintext[n:]
	}
	return out, nil
}

func (c *ControlCipher) DecryptBlock(ciphertextWithTag []byte, blockLen uint16) ([]byte, error) {
	if len(ciphertextWithTag) < int(blockLen)+chacha20poly1305.Overhead {
		return nil, errors.New("airplay2: short control ciphertext")
	}
	aead, err := chacha20poly1305.New(c.readKey[:])
	if err != nil {
		return nil, err
	}
	var aad [2]byte
	binary.LittleEndian.PutUint16(aad[:], blockLen)
	nonce := nonceFromCounter(c.readCtr)
	plain, err := aead.Open(nil, nonce[:], ciphertextWithTag, aad[:])
	if err != nil {
		return nil, err
	}
	c.readCtr++
	return plain, nil
}

func hkdf32(secret, salt, info []byte) ([32]byte, error) {
	var out [32]byte
	r := hkdf.New(sha512.New, secret, salt, info)
	if _, err := io.ReadFull(r, out[:]); err != nil {
		return [32]byte{}, err
	}
	return out, nil
}

func nonceFromCounter(counter uint64) [12]byte {
	var nonce [12]byte
	binary.LittleEndian.PutUint64(nonce[4:12], counter)
	return nonce
}
