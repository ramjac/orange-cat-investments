package cosignverify

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"strings"
	"testing"
)

func fuzzECDSAKeyPair() (privPEM, pubPEM []byte, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), nil
}

func FuzzVerifyBlobSignature(f *testing.F) {
	privPEM, pubPEM, err := fuzzECDSAKeyPair()
	if err != nil {
		f.Skipf("key generation failed: %v", err)
	}
	sig, err := SignBlob(privPEM, []byte("hello oci"))
	if err != nil {
		f.Skipf("signing seed failed: %v", err)
	}
	f.Add(string(pubPEM), "hello oci", sig)
	f.Add(string(pubPEM), "tampered payload", sig)
	f.Add(string(pubPEM), "hello oci", "not-base64!!!")
	f.Add(string(pubPEM), "hello oci", "")
	f.Add("not a pem", "hello oci", sig)
	f.Add("", "", "")

	f.Fuzz(func(t *testing.T, pubKeyPEM, payload, signature string) {
		// Verification must return an error for bad inputs, never panic.
		_ = VerifyBlobSignature([]byte(pubKeyPEM), []byte(payload), signature)
	})
}

func FuzzVerifySHA256Hex(f *testing.F) {
	digest := sha256.Sum256([]byte("hello"))
	f.Add("hello", hex.EncodeToString(digest[:]))
	f.Add("hello", "sha256:"+hex.EncodeToString(digest[:]))
	f.Add("hello", "deadbeef")
	f.Add("", "")
	f.Add("hello", "  "+hex.EncodeToString(digest[:])+"  ")

	f.Fuzz(func(t *testing.T, payload, expectedHex string) {
		if err := VerifySHA256Hex([]byte(payload), expectedHex); err == nil {
			// A passing verification must be for the real digest.
			digest := sha256.Sum256([]byte(payload))
			normalized := strings.ToLower(strings.TrimSpace(expectedHex))
			normalized = strings.TrimPrefix(normalized, "sha256:")
			if hex.EncodeToString(digest[:]) != normalized {
				t.Fatalf("VerifySHA256Hex accepted non-matching digest for payload %q", payload)
			}
		}
	})
}

func FuzzParsePublicKeyPEM(f *testing.F) {
	_, pubPEM, err := fuzzECDSAKeyPair()
	if err != nil {
		f.Skipf("key generation failed: %v", err)
	}
	f.Add(string(pubPEM))
	f.Add("-----BEGIN PUBLIC KEY-----\ninvalid\n-----END PUBLIC KEY-----\n")
	f.Add("garbage")
	f.Add("")

	f.Fuzz(func(t *testing.T, pemData string) {
		_, _ = ParsePublicKeyPEM([]byte(pemData))
	})
}
