package airplay2

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

type PairVerify struct {
	xkey         *ecdh.PrivateKey
	xpub         []byte
	serverPub    []byte
	sessionKey   [32]byte
	sharedSecret []byte
	edPub        ed25519.PublicKey
	edPriv       ed25519.PrivateKey
	identifier   []byte
}

func NewPairVerify(identifier string) (*PairVerify, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if identifier == "" {
		identifier = "q950a-airplay-output"
	}
	return &PairVerify{
		edPub:      pub,
		edPriv:     priv,
		identifier: []byte(identifier),
	}, nil
}

func (p *PairVerify) M1() ([]byte, error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	p.xkey = key
	p.xpub = key.PublicKey().Bytes()
	return EncodeTLV8(TLV8{
		tlvState:     {0x01},
		tlvPublicKey: p.xpub,
	}), nil
}

func (p *PairVerify) M3(m2 []byte) ([]byte, error) {
	if p.xkey == nil {
		return nil, errors.New("airplay2: pair-verify M1 not generated")
	}
	tlv, err := ParseTLV8(m2)
	if err != nil {
		return nil, err
	}
	if errCode := tlvErrorValue(tlv); errCode != 0 {
		return nil, fmt.Errorf("airplay2: pair-verify M2 error %#x", errCode)
	}
	if state := tlvStateValue(tlv); state != 0x02 {
		return nil, fmt.Errorf("airplay2: pair-verify M2 state=%#x, want 0x02", state)
	}
	serverPub := tlv[tlvPublicKey]
	if len(serverPub) != 32 {
		return nil, fmt.Errorf("airplay2: pair-verify M2 public key len=%d, want 32", len(serverPub))
	}
	encrypted := tlv[tlvEncrypted]
	if len(encrypted) == 0 {
		return nil, errors.New("airplay2: pair-verify M2 missing encrypted data")
	}
	peer, err := ecdh.X25519().NewPublicKey(serverPub)
	if err != nil {
		return nil, err
	}
	shared, err := p.xkey.ECDH(peer)
	if err != nil {
		return nil, err
	}
	p.serverPub = append([]byte(nil), serverPub...)
	p.sharedSecret = append([]byte(nil), shared...)
	sessionKey, err := hkdf32(shared, []byte("Pair-Verify-Encrypt-Salt"), []byte("Pair-Verify-Encrypt-Info"))
	if err != nil {
		return nil, err
	}
	p.sessionKey = sessionKey

	// Decrypting M2 proves we derived the same ECDH session key. The server
	// signature is intentionally not enforced here because some AirPlay
	// receivers omit a separately trusted LTPK in transient/persistent hybrids.
	if _, err := openPairVerify(sessionKey, "PV-Msg02", encrypted); err != nil {
		return nil, fmt.Errorf("airplay2: decrypt pair-verify M2: %w", err)
	}

	signed := make([]byte, 0, len(p.xpub)+len(p.identifier)+len(p.serverPub))
	signed = append(signed, p.xpub...)
	signed = append(signed, p.identifier...)
	signed = append(signed, p.serverPub...)
	signature := ed25519.Sign(p.edPriv, signed)
	inner := EncodeTLV8(TLV8{
		0x01:         p.identifier,
		tlvPublicKey: p.edPub,
		tlvSignature: signature,
	})
	sealed, err := sealPairVerify(sessionKey, "PV-Msg03", inner)
	if err != nil {
		return nil, err
	}
	return EncodeTLV8(TLV8{
		tlvState:     {0x03},
		tlvEncrypted: sealed,
	}), nil
}

func (p *PairVerify) Complete(m4 []byte) ([]byte, error) {
	if len(m4) > 0 {
		tlv, err := ParseTLV8(m4)
		if err != nil {
			return nil, err
		}
		if errCode := tlvErrorValue(tlv); errCode != 0 {
			return nil, fmt.Errorf("airplay2: pair-verify M4 error %#x", errCode)
		}
		if state := tlvStateValue(tlv); state != 0 && state != 0x04 {
			return nil, fmt.Errorf("airplay2: pair-verify M4 state=%#x, want 0x04", state)
		}
	}
	return append([]byte(nil), p.sharedSecret...), nil
}

func sealPairVerify(key [32]byte, nonceText string, plaintext []byte) ([]byte, error) {
	aead, err := chacha20poly1305.New(key[:])
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, pairVerifyNonce(nonceText), plaintext, nil), nil
}

func openPairVerify(key [32]byte, nonceText string, ciphertext []byte) ([]byte, error) {
	aead, err := chacha20poly1305.New(key[:])
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, pairVerifyNonce(nonceText), ciphertext, nil)
}

func pairVerifyNonce(text string) []byte {
	var nonce [chacha20poly1305.NonceSize]byte
	copy(nonce[4:], []byte(text))
	return nonce[:]
}
