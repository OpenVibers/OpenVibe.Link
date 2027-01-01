package restream

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

// own-seal.json was made by OpenRestream's own server/own-seal.js (testdata/own-seal-fixture.js makes it again).
func TestLinkOpensWhatOpenRestreamsOwnSealMade(t *testing.T) {
	raw, err := os.ReadFile("testdata/own-seal.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Alg         string
		TestMachine struct{ D, X string } `json:"test_machine"`
		Cases       []struct {
			Context, Plain string
			Sealed         sealedValue
		}
	}
	if err := json.Unmarshal(raw, &fx); err != nil || len(fx.Cases) < 3 || fx.Alg != sealAlg {
		t.Fatalf("fixture: %v %+v", err, fx)
	}
	d, _ := base64.RawURLEncoding.DecodeString(fx.TestMachine.D)
	run, err := ecdh.X25519().NewPrivateKey(d)
	if err != nil || base64.RawURLEncoding.EncodeToString(run.PublicKey().Bytes()) != fx.TestMachine.X {
		t.Fatalf("the fixture's machine key: %v", err)
	}
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	for _, c := range fx.Cases {
		plain, err := openSealed(&c.Sealed, run, c.Context)
		if err != nil || string(plain) != c.Plain {
			t.Fatalf("%s: %q %v", c.Context, plain, err)
		}
		if _, err := openSealed(&c.Sealed, run, c.Context+"x"); err != errNotSealedHere {
			t.Fatalf("%s opened for another output, epoch or field", c.Context)
		}
		if _, err := openSealed(&c.Sealed, other, c.Context); err != errNotSealedHere {
			t.Fatalf("%s opened with another machine's key", c.Context)
		}
		bad := c.Sealed
		bad.Tag = base64.RawURLEncoding.EncodeToString(make([]byte, 16))
		if _, err := openSealed(&bad, run, c.Context); err != errNotSealedHere {
			t.Fatal("a changed tag opened")
		}
		bad = c.Sealed
		bad.Epk = base64.RawURLEncoding.EncodeToString(make([]byte, 32)) // a low-order point: no secret comes of it
		if _, err := openSealed(&bad, run, c.Context); err != errNotSealedHere {
			t.Fatal("a low-order epk opened")
		}
	}
	// The fake's sealer (below) makes what the real one makes: Link opens both the same way.
	if plain, err := openSealed(sealTo(t, fx.TestMachine.X, "k", "a/b/1/stream_key"), run, "a/b/1/stream_key"); err != nil || string(plain) != "k" {
		t.Fatalf("the fake's sealer: %v", err)
	}
	if _, err := openSealed(nil, run, "x"); err != errNotSealedHere {
		t.Fatal("no sealed value opened")
	}
}

// sealTo is server/own-seal.js's seal, for the fake OpenRestream of ownworker_test.go.
func sealTo(t *testing.T, machineKey, plain, context string) *sealedValue {
	b64 := base64.RawURLEncoding
	raw, _ := b64.DecodeString(machineKey)
	to, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	shared, _ := eph.ECDH(to)
	epk := b64.EncodeToString(eph.PublicKey().Bytes())
	info := "openre.own-machine.v1:" + context
	key, _ := hkdf.Key(sha256.New, shared, []byte(epk+"."+machineKey), info, 32)
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	iv := make([]byte, 12)
	_, _ = rand.Read(iv)
	out := gcm.Seal(nil, iv, []byte(plain), []byte(info))
	return &sealedValue{Alg: sealAlg, Epk: epk, IV: b64.EncodeToString(iv), CT: b64.EncodeToString(out[:len(out)-16]), Tag: b64.EncodeToString(out[len(out)-16:])}
}
