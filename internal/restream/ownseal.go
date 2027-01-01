package restream

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// sealedValue is one value OpenRestream sealed to this run's X25519 key (OpenRestream's server/own-seal.js):
//
//	key = HKDF-SHA256(ikm = X25519(epk, run key), salt = "<epk>.<run public key>", info = "openre.own-machine.v1:<context>", 32)
//	AES-256-GCM, a 12-byte iv, the same info as additional data; context = "<machine>/<output>/<epoch>/<field>"
//
// Every part is base64url without padding, as in a JWK.
type sealedValue struct {
	Alg string `json:"alg"`
	Epk string `json:"epk"`
	IV  string `json:"iv"`
	CT  string `json:"ct"`
	Tag string `json:"tag"`
}

const sealAlg = "X25519-HKDF-SHA256-A256GCM"

var errNotSealedHere = errors.New("the place's key was not sealed to this machine for this run")

// openSealed opens one value in memory. The context binds it to one machine, one output, one epoch and one field, so a
// value sealed for another of them never opens here.
func openSealed(v *sealedValue, run *ecdh.PrivateKey, context string) ([]byte, error) {
	b64 := base64.RawURLEncoding
	if v == nil || v.Alg != sealAlg {
		return nil, errNotSealedHere
	}
	epk, err1 := b64.DecodeString(v.Epk)
	iv, err2 := b64.DecodeString(v.IV)
	ct, err3 := b64.DecodeString(v.CT)
	tag, err4 := b64.DecodeString(v.Tag)
	if err := errors.Join(err1, err2, err3, err4); err != nil || len(iv) != 12 || len(tag) != 16 {
		return nil, errNotSealedHere
	}
	pub, err := ecdh.X25519().NewPublicKey(epk)
	if err != nil {
		return nil, errNotSealedHere
	}
	shared, err := run.ECDH(pub) // a low-order point gives all zeros: an error here
	if err != nil {
		return nil, errNotSealedHere
	}
	info := "openre.own-machine.v1:" + context
	key, err := hkdf.Key(sha256.New, shared, []byte(v.Epk+"."+b64.EncodeToString(run.PublicKey().Bytes())), info, 32)
	if err != nil {
		return nil, errNotSealedHere
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errNotSealedHere
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errNotSealedHere
	}
	plain, err := gcm.Open(nil, iv, append(ct, tag...), []byte(info))
	if err != nil {
		return nil, errNotSealedHere
	}
	return plain, nil
}
