package access

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

// Passkeys follow W3C Web Authentication, sections 7.1 and 7.2. The checks of a
// signature are Go's own; what is written here is only which bytes are checked.
// Attestation, the maker's statement about a device, is not asked for and not
// looked at: any authenticator that verifies its owner will do.

// Passkey is one credential of an account.
type Passkey struct {
	ID      string    `json:"id"`
	Key     string    `json:"key"` // PKIX, base64url
	Alg     int       `json:"alg"`
	Count   uint32    `json:"count"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used,omitzero"`
}

const (
	algES256 = -7
	algEdDSA = -8
	algRS256 = -257

	flagPresent  = 1 << 0
	flagVerified = 1 << 2
	flagMayBack  = 1 << 3
	flagBacked   = 1 << 4
	flagKey      = 1 << 6
	flagExtra    = 1 << 7
)

func webDecode(text string, limit int) []byte {
	if len(text) == 0 || len(text) > limit*4/3+4 || strings.ContainsAny(text, "\r\n") {
		return nil
	}
	b, err := b64.DecodeString(text)
	if err != nil || len(b) > limit {
		return nil
	}
	return b
}

// clientData checks what the browser says it signed for: the kind of request,
// the challenge of this server and the exact origin, not inside another page.
func clientData(raw []byte, kind, challenge string, o *Origin) bool {
	if unique(json.NewDecoder(bytes.NewReader(raw)), 0) != nil {
		return false
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	got, _ := fields["challenge"].(string)
	if cross, there := fields["crossOrigin"]; there && cross != false {
		return false
	}
	if _, there := fields["topOrigin"]; there {
		return false
	}
	return fields["type"] == kind && same(got, challenge) && fields["origin"] == o.URL
}

type authData struct {
	flags byte
	count uint32
	id    []byte
	key   map[any]any
}

func parseAuthData(raw []byte, o *Origin, create bool) *authData {
	if len(raw) < 37 {
		return nil
	}
	want := sha256.Sum256([]byte(o.RPID))
	if !bytes.Equal(raw[:32], want[:]) {
		return nil
	}
	a := &authData{flags: raw[32], count: binary.BigEndian.Uint32(raw[33:37])}
	rest := raw[37:]
	// A passkey replaces the password and the second factor, so the device must
	// have checked its owner (a fingerprint, a face or its PIN), not just a touch.
	if a.flags&flagPresent == 0 || a.flags&flagVerified == 0 || a.flags&flagBacked != 0 && a.flags&flagMayBack == 0 {
		return nil
	}
	if (a.flags&flagKey != 0) != create {
		return nil
	}
	if create {
		if len(rest) < 18 {
			return nil
		}
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n < 16 || n > 1023 || len(rest) < n {
			return nil
		}
		a.id, rest = rest[:n:n], rest[n:]
		var err error
		if a.key, rest, err = cborMap(rest); err != nil {
			return nil
		}
	}
	if a.flags&flagExtra != 0 {
		var err error
		if _, rest, err = cborMap(rest); err != nil {
			return nil
		}
	}
	if len(rest) != 0 {
		return nil
	}
	return a
}

// publicKey turns a COSE key into Go's type. Exactly the parameters that belong
// to its kind may be there.
func publicKey(m map[any]any) (crypto.PublicKey, int) {
	num := func(label int64) int64 { n, _ := m[label].(int64); return n }
	raw := func(label int64) []byte { b, _ := m[label].([]byte); return b }
	alg := num(3)
	switch {
	case alg == algES256 && num(1) == 2 && num(-1) == 1 && len(m) == 5:
		x, y := raw(-2), raw(-3)
		if len(x) != 32 || len(y) != 32 {
			return nil, 0
		}
		// crypto/ecdh refuses a point that is not on the curve.
		if _, err := ecdh.P256().NewPublicKey(append(append([]byte{4}, x...), y...)); err != nil {
			return nil, 0
		}
		return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, algES256
	case alg == algEdDSA && num(1) == 1 && num(-1) == 6 && len(m) == 4:
		if x := raw(-2); len(x) == ed25519.PublicKeySize {
			return ed25519.PublicKey(x), algEdDSA
		}
	case alg == algRS256 && num(1) == 3 && len(m) == 4:
		n, e := raw(-1), raw(-2)
		if len(n) < 256 || len(n) > 512 || n[0] == 0 || n[len(n)-1]&1 == 0 || !bytes.Equal(e, []byte{1, 0, 1}) {
			return nil, 0
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: 65537}, algRS256
	}
	return nil, 0
}

func signed(p *Passkey, message, signature []byte) bool {
	der := webDecode(p.Key, 1024)
	key, err := x509.ParsePKIXPublicKey(der)
	if der == nil || err != nil {
		return false
	}
	digest := sha256.Sum256(message)
	switch key := key.(type) {
	case *ecdsa.PublicKey:
		return p.Alg == algES256 && ecdsa.VerifyASN1(key, digest[:], signature)
	case ed25519.PublicKey:
		return p.Alg == algEdDSA && len(signature) == ed25519.SignatureSize && ed25519.Verify(key, message, signature)
	case *rsa.PublicKey:
		return p.Alg == algRS256 && rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) == nil
	}
	return false
}

// Created is what a browser answers to a request for a new passkey.
type Created struct {
	ID       string `json:"id"`
	Client   string `json:"client"`
	Attested string `json:"attested"`
	Name     string `json:"name"`
}

func (c *Created) verify(challenge string, o *Origin) *Passkey {
	client, attested := webDecode(c.Client, 4096), webDecode(c.Attested, 16<<10)
	if client == nil || attested == nil || !clientData(client, "webauthn.create", challenge, o) {
		return nil
	}
	object, rest, err := cborMap(attested)
	if err != nil || len(rest) != 0 || len(object) != 3 {
		return nil
	}
	_, format := object["fmt"].(string)
	_, statement := object["attStmt"].(map[any]any)
	raw, ok := object["authData"].([]byte)
	if !format || !statement || !ok {
		return nil
	}
	data := parseAuthData(raw, o, true)
	if data == nil || b64.EncodeToString(data.id) != c.ID {
		return nil
	}
	key, alg := publicKey(data.key)
	if key == nil {
		return nil
	}
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return nil
	}
	return &Passkey{ID: c.ID, Key: b64.EncodeToString(der), Alg: alg, Count: data.count}
}

// Asserted is what a browser answers to a request to sign in with a passkey.
type Asserted struct {
	ID        string `json:"id"`
	Client    string `json:"client"`
	Data      string `json:"data"`
	Signature string `json:"signature"`
	User      string `json:"user"`
}

// verify checks a stored passkey and moves its counter on. The caller saves p.
func (a *Asserted) verify(p *Passkey, challenge string, o *Origin, now time.Time) bool {
	client, raw, signature := webDecode(a.Client, 4096), webDecode(a.Data, 4096), webDecode(a.Signature, 1024)
	if client == nil || raw == nil || signature == nil || a.ID != p.ID || !clientData(client, "webauthn.get", challenge, o) {
		return false
	}
	data := parseAuthData(raw, o, false)
	if data == nil {
		return false
	}
	digest := sha256.Sum256(client)
	if !signed(p, append(raw[:len(raw):len(raw)], digest[:]...), signature) {
		return false
	}
	// A counter that does not move on means that the key was copied. Passkeys
	// that are synced between devices always send 0.
	if (data.count != 0 || p.Count != 0) && data.count <= p.Count {
		return false
	}
	p.Count, p.Used = data.count, now.UTC().Truncate(time.Second)
	return true
}
