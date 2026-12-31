package access

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Passwords are kept as PBKDF2-HMAC-SHA256, the one password hash that Go's own
// library has. Its cost is stored with each hash, so it can be raised later.
const (
	passwordRounds = 600_000
	passwordSalt   = 16
	passwordKey    = 32
	minPassword    = 12
	maxPassword    = 256
)

var b64 = base64.RawURLEncoding.Strict()

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func randomHex(n int) string { return hex.EncodeToString(randomBytes(n)) }

func hexText(s string, n int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(s) == n && hex.EncodeToString(b) == s
}

// Codes are shown to people, so the alphabet leaves out look-alikes. Every
// letter is five random bits.
var codeAlphabet = base32.NewEncoding("ABCDEFGHJKLMNPQRSTUVWXYZ23456789").WithPadding(base32.NoPadding)

func randomCode(size, groups int) string {
	text := codeAlphabet.EncodeToString(randomBytes((size*groups*5 + 7) / 8))[:size*groups]
	parts := make([]string, groups)
	for i := range parts {
		parts[i] = text[i*size : (i+1)*size]
	}
	return strings.Join(parts, "-")
}

// hashCode is enough for codes: they are 80 random bits or more, not chosen.
func hashCode(code string) string {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	sum := sha256.Sum256([]byte("talos code\x00" + code))
	return hex.EncodeToString(sum[:])
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func checkPassword(name, password string) error {
	letters := map[rune]bool{}
	for _, r := range password {
		letters[r] = true
	}
	switch {
	case !utf8.ValidString(password) || len(password) > maxPassword:
		return Problem("that password is too long")
	case utf8.RuneCountInString(password) < minPassword:
		return Problem("a password needs at least 12 characters")
	case len(letters) < 5 || strings.Contains(strings.ToLower(password), "password1234") ||
		len(name) > 3 && len(password) < len(name)+8 && strings.Contains(strings.ToLower(password), name):
		return Problem("that password is too easy to guess")
	}
	return nil
}

func derive(password string, salt []byte, rounds int) []byte {
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, passwordKey)
	if err != nil {
		return nil
	}
	return key
}

func hashPassword(password string) (string, error) {
	salt := randomBytes(passwordSalt)
	key := derive(password, salt, passwordRounds)
	if key == nil {
		return "", Problem("this Go library refuses the password hash")
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", passwordRounds, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// noPassword is checked when there is no such account or it has no password, so
// that the answer takes as long.
var noPassword = "pbkdf2-sha256$" + strconv.Itoa(passwordRounds) + "$" + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)

func passwordFits(encoded, password string) bool {
	real := encoded != ""
	if !real {
		encoded = noPassword
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || len(password) > maxPassword {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	salt, errSalt := b64.DecodeString(parts[2])
	want, errKey := b64.DecodeString(parts[3])
	if err != nil || errSalt != nil || errKey != nil || rounds < 100_000 || rounds > 10_000_000 || len(salt) < 16 || len(want) != passwordKey {
		return false
	}
	return subtle.ConstantTimeCompare(derive(password, salt, rounds), want) == 1 && real
}

// The usual settings of authenticator apps: SHA-1, six digits, 30 seconds
// (RFC 6238). One step either side is accepted for clocks that differ.
const totpStep = 30

var totpText = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	binary.Write(mac, binary.BigEndian, uint64(step))
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:at+4])&0x7fffffff%1_000_000)
}

// use accepts a code once. The caller saves t in the same step.
func (t *TOTP) use(code string, now time.Time) bool {
	secret, err := totpText.DecodeString(t.Secret)
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if err != nil || len(secret) < 20 || len(code) != 6 {
		return false
	}
	current := now.Unix() / totpStep
	for step := current - 1; step <= current+1; step++ {
		if step > t.Last && same(totpCode(secret, step), code) {
			t.Last = step
			return true
		}
	}
	return false
}

// recover accepts a recovery code once.
func (t *TOTP) recover(code string) bool {
	hash := hashCode(code)
	for i, one := range t.Recovery {
		if same(one, hash) {
			t.Recovery = append(t.Recovery[:i:i], t.Recovery[i+1:]...)
			return true
		}
	}
	return false
}

func totpLink(secret, name, host string) string {
	return "otpauth://totp/" + url.PathEscape("Talos ("+host+"):"+name) + "?secret=" + secret + "&issuer=" + url.QueryEscape("Talos ("+host+")")
}
