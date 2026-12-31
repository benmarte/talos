package access

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sort"
	"syscall"
	"testing"
	"time"
)

func mkfifo(path string) error { return syscall.Mkfifo(path, 0600) }

// ── a software authenticator, only for these tests ───────────────────────────

type cborKey struct {
	key, value any
}

func cborHead(kind byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{kind<<5 | byte(n)}
	case n < 1<<8:
		return []byte{kind<<5 | 24, byte(n)}
	case n < 1<<16:
		return binary.BigEndian.AppendUint16([]byte{kind<<5 | 25}, uint16(n))
	}
	return binary.BigEndian.AppendUint32([]byte{kind<<5 | 26}, uint32(n))
}

func cborEncode(v any) []byte {
	switch v := v.(type) {
	case int:
		if v < 0 {
			return cborHead(1, uint64(-1-v))
		}
		return cborHead(0, uint64(v))
	case []byte:
		return append(cborHead(2, uint64(len(v))), v...)
	case string:
		return append(cborHead(3, uint64(len(v))), v...)
	case []cborKey:
		out := cborHead(5, uint64(len(v)))
		for _, one := range v {
			out = append(append(out, cborEncode(one.key)...), cborEncode(one.value)...)
		}
		return out
	}
	panic("type")
}

type device struct {
	id    []byte
	key   crypto.Signer
	count uint32
	flags byte
	rp    string
}

func newDevice(t *testing.T, alg int) *device {
	t.Helper()
	d := &device{id: randomBytes(32), flags: flagPresent | flagVerified, rp: "talos.example.test"}
	var err error
	switch alg {
	case algES256:
		d.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case algEdDSA:
		_, d.key, err = ed25519.GenerateKey(rand.Reader)
	case algRS256:
		d.key, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *device) cose() []cborKey {
	switch k := d.key.Public().(type) {
	case *ecdsa.PublicKey:
		return []cborKey{{1, 2}, {3, algES256}, {-1, 1}, {-2, k.X.FillBytes(make([]byte, 32))}, {-3, k.Y.FillBytes(make([]byte, 32))}}
	case ed25519.PublicKey:
		return []cborKey{{1, 1}, {3, algEdDSA}, {-1, 6}, {-2, []byte(k)}}
	case *rsa.PublicKey:
		return []cborKey{{1, 3}, {3, algRS256}, {-1, k.N.Bytes()}, {-2, []byte{1, 0, 1}}}
	}
	return nil
}

func (d *device) authData(create bool, cose []cborKey) []byte {
	sum := sha256.Sum256([]byte(d.rp))
	flags := d.flags
	if create {
		flags |= flagKey
	}
	out := binary.BigEndian.AppendUint32(append(sum[:], flags), d.count)
	if create {
		out = append(out, make([]byte, 16)...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(d.id)))
		out = append(append(out, d.id...), cborEncode(cose)...)
	}
	return out
}

func attested(auth []byte) string {
	return b64.EncodeToString(cborEncode([]cborKey{{"fmt", "none"}, {"attStmt", []cborKey{}}, {"authData", auth}}))
}

func clientJSON(kind, challenge, origin, more string) []byte {
	return []byte(`{"type":"` + kind + `","challenge":"` + challenge + `","origin":"` + origin + `"` + more + `}`)
}

const site = "https://talos.example.test"

func (d *device) create(challenge string) *Created {
	return &Created{ID: b64.EncodeToString(d.id), Client: b64.EncodeToString(clientJSON("webauthn.create", challenge, site, `,"crossOrigin":false`)), Attested: attested(d.authData(true, d.cose())), Name: "Key"}
}

func (d *device) get(t *testing.T, client []byte, user string) *Asserted {
	t.Helper()
	auth := d.authData(false, nil)
	digest := sha256.Sum256(client)
	message := append(auth[:len(auth):len(auth)], digest[:]...)
	var sig []byte
	var err error
	if _, ed := d.key.(ed25519.PrivateKey); ed {
		sig, err = d.key.Sign(rand.Reader, message, crypto.Hash(0))
	} else {
		sum := sha256.Sum256(message)
		sig, err = d.key.Sign(rand.Reader, sum[:], crypto.SHA256)
	}
	if err != nil {
		t.Fatal(err)
	}
	return &Asserted{ID: b64.EncodeToString(d.id), Client: b64.EncodeToString(client), Data: b64.EncodeToString(auth), Signature: b64.EncodeToString(sig), User: b64.EncodeToString([]byte(user))}
}

func TestPasskeys(t *testing.T) {
	t.Parallel()
	o, _ := ParseOrigin(site)
	for _, alg := range []int{algES256, algEdDSA, algRS256} {
		s, c := fixture(t)
		p, _ := login(t, s, "ann")
		d := newDevice(t, alg)
		n, err := s.BeginPasskey(p, o)
		if err != nil {
			t.Fatal(err)
		}
		made := d.create(n.Challenge)
		if err := s.AddPasskey(p, made, o); err != nil {
			t.Fatal(alg, err)
		}
		if s.AddPasskey(p, made, o) == nil {
			t.Error("a registration worked twice")
		}
		in := func(change func(*Asserted), client func(string) []byte) error {
			challenge := s.PasskeyChallenge()
			d.count++
			text := clientJSON("webauthn.get", challenge, site, "")
			if client != nil {
				text = client(challenge)
			}
			a := d.get(t, text, p.ID)
			if change != nil {
				change(a)
			}
			g, err := s.PasskeySignIn(a, o, "", "")
			if err == nil && g.Token == "" {
				t.Fatal("no session")
			}
			return err
		}
		if err := in(nil, nil); err != nil {
			t.Fatal(alg, err)
		}
		bad := map[string]error{
			"signature": in(func(a *Asserted) {
				b := webDecode(a.Signature, 1024)
				b[len(b)-1] ^= 1
				a.Signature = b64.EncodeToString(b)
			}, nil),
			"data":      in(func(a *Asserted) { b := webDecode(a.Data, 1024); b[36]++; a.Data = b64.EncodeToString(b) }, nil),
			"trailing":  in(func(a *Asserted) { a.Data = b64.EncodeToString(append(webDecode(a.Data, 1024), 0)) }, nil),
			"user":      in(func(a *Asserted) { a.User = b64.EncodeToString([]byte("somebody")) }, nil),
			"no user":   in(func(a *Asserted) { a.User = "" }, nil),
			"other key": in(func(a *Asserted) { a.ID = b64.EncodeToString(randomBytes(32)) }, nil),
			"kind":      in(nil, func(ch string) []byte { return clientJSON("webauthn.create", ch, site, "") }),
			"origin":    in(nil, func(ch string) []byte { return clientJSON("webauthn.get", ch, "https://evil.example.test", "") }),
			"http":      in(nil, func(ch string) []byte { return clientJSON("webauthn.get", ch, "http://talos.example.test", "") }),
			"framed":    in(nil, func(ch string) []byte { return clientJSON("webauthn.get", ch, site, `,"crossOrigin":true`) }),
			"top":       in(nil, func(ch string) []byte { return clientJSON("webauthn.get", ch, site, `,"topOrigin":"https://x.test"`) }),
			"twice":     in(nil, func(ch string) []byte { return clientJSON("webauthn.get", ch, site, `,"origin":"`+site+`"`) }),
			"made-up":   in(nil, func(string) []byte { return clientJSON("webauthn.get", b64.EncodeToString(randomBytes(56)), site, "") }),
			"create's":  in(nil, func(string) []byte { return clientJSON("webauthn.get", s.ask("create", p.ID), site, "") }),
			"empty":     in(nil, func(string) []byte { return clientJSON("webauthn.get", "", site, "") }),
		}
		d.flags = flagPresent
		bad["owner not checked"] = in(nil, nil)
		d.flags = flagVerified
		bad["not present"] = in(nil, nil)
		d.flags = flagPresent | flagVerified | flagBacked
		bad["backed up, but may not be"] = in(nil, nil)
		d.flags = flagPresent | flagVerified | flagKey
		bad["key data"] = in(nil, nil)
		d.flags = flagPresent | flagVerified | flagExtra
		bad["extensions missing"] = in(nil, nil)
		d.flags, d.rp = flagPresent|flagVerified, "example.test"
		bad["another site"] = in(nil, nil)
		d.rp = "talos.example.test"
		d.count = 0
		bad["counter goes back"] = in(nil, nil)
		for name, err := range bad {
			if !errors.Is(err, ErrDenied) {
				t.Errorf("%d %s: %v", alg, name, err)
			}
		}
		d.count = 1000
		if err := in(nil, nil); err != nil {
			t.Errorf("%d: a good sign-in after bad ones: %v", alg, err)
		}
		// The same answer again, and one that comes too late.
		challenge := s.PasskeyChallenge()
		d.count++
		a := d.get(t, clientJSON("webauthn.get", challenge, site, ""), p.ID)
		if _, err := s.PasskeySignIn(a, o, "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PasskeySignIn(a, o, "", ""); !errors.Is(err, ErrDenied) {
			t.Error("replayed")
		}
		challenge = s.PasskeyChallenge()
		d.count++
		a = d.get(t, clientJSON("webauthn.get", challenge, site, ""), p.ID)
		c.add(6 * time.Minute)
		if _, err := s.PasskeySignIn(a, o, "", ""); !errors.Is(err, ErrDenied) {
			t.Error("too late")
		}
		// A disabled account's key opens nothing, and it does confirm its own owner only.
		p2, _ := login(t, s, "vic")
		d.count++
		a = d.get(t, clientJSON("webauthn.get", s.PasskeyChallenge(), site, ""), p.ID)
		if s.ConfirmPasskey(p2, a, o) == nil {
			t.Error("confirmed somebody else")
		}
	}
}

// Synced passkeys always send 0, and that is not a copy.
func TestPasskeyWithoutCounter(t *testing.T) {
	t.Parallel()
	o, _ := ParseOrigin(site)
	s, _ := fixture(t)
	p, _ := login(t, s, "ann")
	d := newDevice(t, algES256)
	n, _ := s.BeginPasskey(p, o)
	if err := s.AddPasskey(p, d.create(n.Challenge), o); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a := d.get(t, clientJSON("webauthn.get", s.PasskeyChallenge(), site, ""), p.ID)
		if _, err := s.PasskeySignIn(a, o, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	// One answer from two connections at the same moment opens one session.
	a := d.get(t, clientJSON("webauthn.get", s.PasskeyChallenge(), site, ""), p.ID)
	results := make(chan error, 8)
	for range cap(results) {
		go func() { _, err := s.PasskeySignIn(a, o, "", ""); results <- err }()
	}
	good := 0
	for range cap(results) {
		if <-results == nil {
			good++
		}
	}
	if good != 1 {
		t.Error("one answer opened", good)
	}
}

func TestBadRegistrations(t *testing.T) {
	t.Parallel()
	o, _ := ParseOrigin(site)
	s, _ := fixture(t)
	p, _ := login(t, s, "ann")
	d := newDevice(t, algES256)
	good := d.cose()
	with := func(cose []cborKey) func(string) *Created {
		return func(ch string) *Created {
			c := d.create(ch)
			c.Attested = attested(d.authData(true, cose))
			return c
		}
	}
	flags := func(f byte) func(string) *Created {
		return func(ch string) *Created {
			old := d.flags
			defer func() { d.flags = old }()
			d.flags = f
			return d.create(ch)
		}
	}
	for name, make := range map[string]func(string) *Created{
		"not on the curve":  with([]cborKey{good[0], good[1], good[2], good[3], {-3, randomBytes(32)}}),
		"another curve":     with([]cborKey{good[0], good[1], {-1, 2}, good[3], good[4]}),
		"another algorithm": with([]cborKey{good[0], {3, -35}, good[2], good[3], good[4]}),
		"private part":      with(append(good[:5:5], cborKey{-4, randomBytes(32)})),
		"key twice":         with([]cborKey{good[0], good[1], good[2], good[3], good[3]}),
		"no user check":     flags(flagPresent),
		"other id":          func(ch string) *Created { c := d.create(ch); c.ID = b64.EncodeToString(randomBytes(32)); return c },
		"trailing": func(ch string) *Created {
			c := d.create(ch)
			c.Attested = b64.EncodeToString(append(webDecode(c.Attested, 9999), 0))
			return c
		},
		"other origin": func(ch string) *Created {
			c := d.create(ch)
			c.Client = b64.EncodeToString(clientJSON("webauthn.create", ch, "https://x.test", ""))
			return c
		},
		"sign-in's":         func(string) *Created { return d.create(s.PasskeyChallenge()) },
		"another account's": func(string) *Created { return d.create(s.ask("create", "ffff")) },
		"nothing":           func(string) *Created { return &Created{} },
	} {
		n, err := s.BeginPasskey(p, o)
		if err != nil {
			t.Fatal(err)
		}
		if s.AddPasskey(p, make(n.Challenge), o) == nil {
			t.Error(name, "accepted")
		}
	}
	n, _ := s.BeginPasskey(p, o)
	if err := s.AddPasskey(p, d.create(n.Challenge), o); err != nil {
		t.Error("the good one after them:", err)
	}
}

func TestCBORIsStrict(t *testing.T) {
	t.Parallel()
	bad := map[string][]byte{
		"empty": {}, "not a map": {0x01}, "longer form": {0xa1, 0x18, 0x01, 0x01}, "indefinite": {0xbf, 0x01, 0x01, 0xff},
		"cut": {0xa1, 0x01}, "huge string": {0xa1, 0x01, 0x5b, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, "huge map": {0xba, 0xff, 0xff, 0xff, 0xff},
		"tag": {0xa1, 0x01, 0xc0, 0x01}, "float": {0xa1, 0x01, 0xf9, 0x00, 0x00}, "null": {0xa1, 0x01, 0xf6}, "bytes as key": {0xa1, 0x41, 0x01, 0x01},
		"key twice": {0xa2, 0x01, 0x01, 0x01, 0x02}, "bad text": {0xa1, 0x61, 0xff, 0x01}, "too large": {0xa1, 0x01, 0x1b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
	}
	deep := []byte{0xa1, 0x01}
	for range 20 {
		deep = append(deep, 0x81)
	}
	bad["deep"] = append(deep, 0x01)
	names := make([]string, 0, len(bad))
	for name := range bad {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if m, _, err := cborMap(bad[name]); err == nil {
			t.Errorf("%s: %v", name, m)
		}
	}
	if m, rest, err := cborMap([]byte{0xa2, 0x01, 0x20, 0x61, 'a', 0xf5, 0x09}); err != nil || m[int64(1)] != int64(-1) || m["a"] != true || len(rest) != 1 {
		t.Error(m, rest, err)
	}
}

func FuzzCBOR(f *testing.F) {
	f.Add([]byte{0xa1, 0x01, 0x02})
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, rest, err := cborMap(data); err == nil && len(rest) >= len(data) {
			t.Fatal("read nothing")
		}
	})
}
