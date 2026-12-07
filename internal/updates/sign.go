// Package updates is the update feed a chart's author signs and the rules
// a stack's updater follows to move to a newer version
// (docs/stacks/updates.md).
//
// The feed is JSON inside a DSSE envelope signed with Ed25519: the envelope
// of in-toto and Sigstore, which signs the exact bytes of the payload, so no
// canonical JSON is needed.
package updates

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// PayloadType is the DSSE payload type of a feed.
const PayloadType = "application/vnd.differently.update-feed.v1+json"

// KeyPrefix starts a public key as stack.yaml and the setup file write it.
const KeyPrefix = "ed25519:"

// Envelope is a DSSE envelope.
type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"`
	Signatures  []Signature `json:"signatures"`
}

// Signature is one signature of an envelope.
type Signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// pae is DSSE's pre-authentication encoding: what is signed.
func pae(payloadType string, payload []byte) []byte {
	return fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(payloadType), payloadType, len(payload), payload)
}

// ParseKey reads "ed25519:BASE64".
func ParseKey(s string) (ed25519.PublicKey, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), KeyPrefix)
	if !ok {
		return nil, fmt.Errorf("a key is written %sBASE64, not %q", KeyPrefix, s)
	}
	b, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%q is not an Ed25519 public key", s)
	}
	return ed25519.PublicKey(b), nil
}

// FormatKey writes a public key as "ed25519:BASE64".
func FormatKey(k ed25519.PublicKey) string {
	return KeyPrefix + base64.StdEncoding.EncodeToString(k)
}

// KeyID names a key in a signature: the first 16 hex digits of the SHA-256
// of the key.
func KeyID(k ed25519.PublicKey) string {
	sum := sha256.Sum256(k)
	return hex.EncodeToString(sum[:8])
}

// GenerateKey makes a signing key and returns it as PKCS#8 PEM.
func GenerateKey() (ed25519.PublicKey, []byte, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return pub, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParsePrivateKey reads a PKCS#8 PEM Ed25519 key.
func ParsePrivateKey(b []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("the signing key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the signing key: %w", err)
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("the signing key is not an Ed25519 key")
	}
	return priv, nil
}

// Sign wraps a payload in an envelope signed by each key. More than one
// key is how an author rotates: installations that trust either accept it.
func Sign(payload []byte, keys ...ed25519.PrivateKey) ([]byte, error) {
	if len(keys) == 0 {
		return nil, errors.New("no key to sign with")
	}
	env := Envelope{PayloadType: PayloadType, Payload: base64.StdEncoding.EncodeToString(payload)}
	for _, key := range keys {
		pub := key.Public().(ed25519.PublicKey)
		env.Signatures = append(env.Signatures, Signature{
			KeyID: KeyID(pub),
			Sig:   base64.StdEncoding.EncodeToString(ed25519.Sign(key, pae(PayloadType, payload))),
		})
	}
	return json.MarshalIndent(env, "", "  ")
}

// Open checks an envelope's signature against the trusted keys and returns
// its payload and the key that signed it. It refuses an envelope that no
// trusted key signed.
func Open(envelope []byte, trusted []ed25519.PublicKey) ([]byte, ed25519.PublicKey, error) {
	if len(trusted) == 0 {
		return nil, nil, errors.New("no key is trusted to sign this feed")
	}
	var env Envelope
	if err := json.Unmarshal(envelope, &env); err != nil {
		return nil, nil, fmt.Errorf("the feed is not a signed envelope: %w", err)
	}
	if env.PayloadType != PayloadType {
		return nil, nil, fmt.Errorf("the envelope holds %q, not an update feed", env.PayloadType)
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return nil, nil, errors.New("the envelope's payload is not base64")
	}
	msg := pae(env.PayloadType, payload)
	for _, s := range env.Signatures {
		sig, err := base64.StdEncoding.DecodeString(s.Sig)
		if err != nil {
			continue
		}
		// The key id is a hint; every trusted key is tried, so a wrong
		// hint cannot make a good signature fail or a bad one pass.
		for _, k := range trusted {
			if ed25519.Verify(k, msg, sig) {
				return payload, k, nil
			}
		}
	}
	ids := make([]string, 0, len(trusted))
	for _, k := range trusted {
		ids = append(ids, KeyID(k))
	}
	return nil, nil, fmt.Errorf("no trusted key signed the feed (trusted: %s)", strings.Join(ids, ", "))
}
