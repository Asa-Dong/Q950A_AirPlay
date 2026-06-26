package airplay2

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
)

type TransientPairSetup struct {
	srp   *SRPClient
	proof SRPProof
	done  bool
}

func NewTransientPairSetup() *TransientPairSetup {
	return &TransientPairSetup{}
}

func (p *TransientPairSetup) M1() ([]byte, error) {
	srp, err := NewSRPClient([]byte("Pair-Setup"), []byte("3939"))
	if err != nil {
		return nil, err
	}
	p.srp = srp
	return EncodeTLV8(TLV8{
		tlvMethod: {0x00},
		tlvState:  {0x01},
		tlvFlags:  {0x10},
	}), nil
}

func (p *TransientPairSetup) M3(m2 []byte) ([]byte, error) {
	if p.srp == nil {
		return nil, fmt.Errorf("airplay2: transient pair-setup M1 not generated")
	}
	tlv, err := ParseTLV8(m2)
	if err != nil {
		return nil, err
	}
	if errCode := tlvErrorValue(tlv); errCode != 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M2 error %#x", errCode)
	}
	if state := tlvStateValue(tlv); state != 0x02 {
		return nil, fmt.Errorf("airplay2: pair-setup M2 state=%#x, want 0x02", state)
	}
	salt := tlv[tlvSalt]
	serverPK := tlv[tlvPublicKey]
	if len(serverPK) == 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M2 missing server public key")
	}
	proof, err := p.srp.ProcessChallenge(salt, serverPK)
	if err != nil {
		return nil, err
	}
	p.proof = proof
	return EncodeTLV8(TLV8{
		tlvState:     {0x03},
		tlvPublicKey: p.srp.PublicKey(),
		tlvProof:     proof.ClientProof,
	}), nil
}

func (p *TransientPairSetup) Complete(m4 []byte) ([]byte, error) {
	tlv, err := ParseTLV8(m4)
	if err != nil {
		return nil, err
	}
	if errCode := tlvErrorValue(tlv); errCode != 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M4 error %#x", errCode)
	}
	if state := tlvStateValue(tlv); state != 0x04 {
		return nil, fmt.Errorf("airplay2: pair-setup M4 state=%#x, want 0x04", state)
	}
	serverProof := tlv[tlvProof]
	if len(serverProof) == 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M4 missing proof")
	}
	if subtle.ConstantTimeCompare(serverProof, p.proof.ExpectedServerProof) != 1 {
		return nil, fmt.Errorf("airplay2: pair-setup M4 server proof mismatch")
	}
	p.done = true
	return append([]byte(nil), p.proof.SharedSecret...), nil
}

func (p *TransientPairSetup) M5(identifier string) ([]byte, error) {
	if len(p.proof.SharedSecret) == 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M4 not completed")
	}
	if identifier == "" {
		identifier = "q950a-airplay-output"
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	deviceX, err := hkdf32(p.proof.SharedSecret, []byte("Pair-Setup-Controller-Sign-Salt"), []byte("Pair-Setup-Controller-Sign-Info"))
	if err != nil {
		return nil, err
	}
	msg := make([]byte, 0, len(deviceX)+len(identifier)+len(edPub))
	msg = append(msg, deviceX[:]...)
	msg = append(msg, []byte(identifier)...)
	msg = append(msg, edPub...)
	sig := ed25519.Sign(edPriv, msg)
	inner := EncodeTLV8(TLV8{
		0x01:         []byte(identifier),
		tlvPublicKey: edPub,
		tlvSignature: sig,
	})
	sessionKey, err := hkdf32(p.proof.SharedSecret, []byte("Pair-Setup-Encrypt-Salt"), []byte("Pair-Setup-Encrypt-Info"))
	if err != nil {
		return nil, err
	}
	sealed, err := sealPairVerify(sessionKey, "PS-Msg05", inner)
	if err != nil {
		return nil, err
	}
	return EncodeTLV8(TLV8{
		tlvState:     {0x05},
		tlvEncrypted: sealed,
	}), nil
}

func (p *TransientPairSetup) M6(m6 []byte) ([]byte, error) {
	tlv, err := ParseTLV8(m6)
	if err != nil {
		return nil, err
	}
	if errCode := tlvErrorValue(tlv); errCode != 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M6 error %#x", errCode)
	}
	if state := tlvStateValue(tlv); state != 0x06 {
		return nil, fmt.Errorf("airplay2: pair-setup M6 state=%#x, want 0x06", state)
	}
	encrypted := tlv[tlvEncrypted]
	if len(encrypted) == 0 {
		return nil, fmt.Errorf("airplay2: pair-setup M6 missing encrypted data")
	}
	sessionKey, err := hkdf32(p.proof.SharedSecret, []byte("Pair-Setup-Encrypt-Salt"), []byte("Pair-Setup-Encrypt-Info"))
	if err != nil {
		return nil, err
	}
	return openPairVerify(sessionKey, "PS-Msg06", encrypted)
}
