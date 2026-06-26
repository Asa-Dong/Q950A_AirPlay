package airplay2

import (
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"fmt"
	"math/big"
)

const srpNHex = "" +
	"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E08" +
	"8A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B" +
	"302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9" +
	"A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE6" +
	"49286651ECE45B3DC2007CB8A163BF0598DA48361C55D39A69163FA8" +
	"FD24CF5F83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3BE39E772C" +
	"180E86039B2783A2EC07A28FB5C55DF06F4C52C9DE2BCBF695581718" +
	"3995497CEA956AE515D2261898FA051015728E5A8AAAC42DAD33170D" +
	"04507A33A85521ABDF1CBA64ECFB850458DBEF0A8AEA71575D060C7D" +
	"B3970F85A6E1E4C7ABF5AE8CDB0933D71E8C94E04A25619DCEE3D226" +
	"1AD2EE6BF12FFA06D98A0864D87602733EC86A64521F2B18177B200C" +
	"BBE117577A615D6C770988C0BAD946E208E24FA074E5AB3143DB5BFC" +
	"E0FD108E4B82D120A93AD2CAFFFFFFFFFFFFFFFF"

const srpBytes = 384

type SRPClient struct {
	n        *big.Int
	g        *big.Int
	identity []byte
	password []byte
	a        *big.Int
	A        *big.Int
}

type SRPProof struct {
	ClientProof         []byte
	SharedSecret        []byte
	ExpectedServerProof []byte
}

func NewSRPClient(identity, password []byte) (*SRPClient, error) {
	n, ok := new(big.Int).SetString(srpNHex, 16)
	if !ok {
		return nil, errors.New("airplay2: invalid SRP N")
	}
	g := big.NewInt(5)
	var aBytes [32]byte
	if _, err := rand.Read(aBytes[:]); err != nil {
		return nil, err
	}
	a := new(big.Int).SetBytes(aBytes[:])
	A := new(big.Int).Exp(g, a, n)
	return &SRPClient{
		n:        n,
		g:        g,
		identity: append([]byte(nil), identity...),
		password: append([]byte(nil), password...),
		a:        a,
		A:        A,
	}, nil
}

func (c *SRPClient) PublicKey() []byte {
	return padSRP(c.A)
}

func (c *SRPClient) ProcessChallenge(salt, serverPublic []byte) (SRPProof, error) {
	if len(salt) != 16 {
		return SRPProof{}, fmt.Errorf("airplay2: SRP salt len=%d, want 16", len(salt))
	}
	if len(serverPublic) > srpBytes {
		return SRPProof{}, fmt.Errorf("airplay2: SRP server public key len=%d, want <=%d", len(serverPublic), srpBytes)
	}
	B := new(big.Int).SetBytes(serverPublic)
	if new(big.Int).Mod(B, c.n).Sign() == 0 {
		return SRPProof{}, errors.New("airplay2: invalid SRP server public key")
	}

	u := hashInt(padSRP(c.A), padSRP(B))
	if u.Sign() == 0 {
		return SRPProof{}, errors.New("airplay2: invalid SRP u")
	}
	x := computeSRPX(salt, c.identity, c.password)
	k := hashInt(padSRP(c.n), padSRP(c.g))

	gx := new(big.Int).Exp(c.g, x, c.n)
	kgx := new(big.Int).Mod(new(big.Int).Mul(k, gx), c.n)
	base := new(big.Int).Sub(B, kgx)
	base.Mod(base, c.n)
	exponent := new(big.Int).Mul(u, x)
	exponent.Add(exponent, c.a)
	S := new(big.Int).Exp(base, exponent, c.n)

	K := sha512.Sum512(padSRP(S))
	clientProof := computeSRPM1(c.n, c.g, c.identity, salt, c.A, B, K[:])
	expected := sha512.Sum512(append(append(append([]byte{}, padSRP(c.A)...), clientProof...), K[:]...))

	return SRPProof{
		ClientProof:         clientProof,
		SharedSecret:        append([]byte(nil), K[:]...),
		ExpectedServerProof: append([]byte(nil), expected[:]...),
	}, nil
}

func padSRP(v *big.Int) []byte {
	b := v.Bytes()
	if len(b) >= srpBytes {
		return append([]byte(nil), b[len(b)-srpBytes:]...)
	}
	out := make([]byte, srpBytes)
	copy(out[srpBytes-len(b):], b)
	return out
}

func hashInt(parts ...[]byte) *big.Int {
	h := sha512.New()
	for _, part := range parts {
		h.Write(part)
	}
	return new(big.Int).SetBytes(h.Sum(nil))
}

func computeSRPX(salt, identity, password []byte) *big.Int {
	inner := sha512.New()
	inner.Write(identity)
	inner.Write([]byte{':'})
	inner.Write(password)
	innerSum := inner.Sum(nil)

	outer := sha512.New()
	outer.Write(salt)
	outer.Write(innerSum)
	return new(big.Int).SetBytes(outer.Sum(nil))
}

func computeSRPM1(n, g *big.Int, identity, salt []byte, A, B *big.Int, K []byte) []byte {
	hN := sha512.Sum512(padSRP(n))
	hG := sha512.Sum512(g.Bytes())
	var xor [64]byte
	for i := range xor {
		xor[i] = hN[i] ^ hG[i]
	}
	hI := sha512.Sum512(identity)
	h := sha512.New()
	h.Write(xor[:])
	h.Write(hI[:])
	h.Write(salt)
	h.Write(padSRP(A))
	h.Write(padSRP(B))
	h.Write(K)
	return h.Sum(nil)
}
