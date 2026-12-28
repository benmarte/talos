package access

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Service signs people in. What it keeps in memory (attempts, half-finished
// sign-ins and challenges) is bounded, and gone after a restart.
type Service struct {
	Store *Store
	now   func() time.Time

	hashing chan struct{}

	mu       sync.Mutex
	attempts map[string]*attempt
	halfway  map[string]*half
	secret   []byte               // signs the challenges of this process
	spent    map[string]time.Time // challenges that signed somebody in
}

// NewService uses the files of store.
func NewService(store *Store) *Service {
	return &Service{Store: store, now: func() time.Time { return store.now() }, hashing: make(chan struct{}, 2),
		attempts: map[string]*attempt{}, halfway: map[string]*half{}, secret: randomBytes(32), spent: map[string]time.Time{}}
}

type attempt struct {
	failed      int
	account     bool // of a real account: never dropped to make room
	until, last time.Time
}
type half struct {
	user, device string
	epoch, tries int
	expires      time.Time
}

const (
	freeTries    = 5
	maxWait      = 15 * time.Minute
	forget       = time.Hour
	maxAttempts  = 4096
	maxHalf      = 512
	halfLife     = 5 * time.Minute
	fromFailures = 20 // from one address, before that address waits
)

// Attempts are counted for the name, whether or not there is such an account,
// and for the visitor's address where a proxy names it. A limit on a name stops
// guessing at the cost that somebody can keep its owner waiting; a passkey, and
// the dashboard on the machine itself, work all the same.
func attemptKeys(name, client string) map[string]int {
	keys := map[string]int{"name " + shortHash(name): freeTries}
	if client != "" {
		keys["from "+shortHash(client)] = fromFailures
	}
	return keys
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func (s *Service) allowed(name, client string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var wait time.Duration
	for key := range attemptKeys(name, client) {
		if a := s.attempts[key]; a != nil {
			wait = max(wait, a.until.Sub(s.now()))
		}
	}
	if wait > 0 {
		return &Throttled{Retry: wait}
	}
	return nil
}

func (s *Service) failed(name, client string, account bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, a := range s.attempts {
		if len(s.attempts) < maxAttempts {
			break
		}
		if !a.account {
			delete(s.attempts, key)
		}
	}
	for key, free := range attemptKeys(name, client) {
		a := s.attempts[key]
		if a == nil || now.Sub(a.last) > forget && now.After(a.until) {
			a = &attempt{}
			s.attempts[key] = a
		}
		a.failed++
		a.last = now
		a.account = a.account || account && strings.HasPrefix(key, "name ")
		if over := a.failed - free; over >= 0 {
			wait := maxWait
			if over < 8 {
				wait = min(maxWait, 5*time.Second<<over)
			}
			a.until = now.Add(wait)
		}
	}
}

func (s *Service) succeeded(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.attempts, "name "+shortHash(name))
}

// slow runs a password hash, two at a time at most: anybody can ask for one.
func (s *Service) slow(work func()) error {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
		work()
		return nil
	case <-timer.C:
		return ErrBusy
	}
}

// Grant is the end of a sign-in: a session token for the browser's cookie, or
// the ticket for the second factor.
type Grant struct {
	Token  string
	Ticket string
	Life   time.Duration
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte("talos session\x00" + token))
	return hex.EncodeToString(sum[:])
}

// csrf belongs to one session and cannot be worked out without its token.
func csrf(token string) string {
	sum := sha256.Sum256([]byte("talos csrf\x00" + token))
	return hex.EncodeToString(sum[:])
}

func (s *Service) open(state *State, u *User, method, device string) *Grant {
	now := s.now().UTC().Truncate(time.Second)
	token := randomHex(32)
	state.prune(now)
	own := 0
	for i := len(state.Sessions) - 1; i >= 0; i-- { // the newest are at the end
		if state.Sessions[i].User == u.ID {
			if own++; own >= maxPerUser {
				state.Sessions = slices.Delete(state.Sessions, i, i+1)
			}
		}
	}
	if len(state.Sessions) >= maxSessions {
		state.Sessions = slices.Delete(state.Sessions, 0, len(state.Sessions)-maxSessions+1)
	}
	state.Sessions = append(state.Sessions, Session{Hash: tokenHash(token), User: u.ID, Epoch: u.Epoch, Method: method, Device: device, Created: now, Seen: now, Proved: now})
	life, _ := limits(u.Role)
	return &Grant{Token: token, Life: life}
}

// Password is the first step for people with a password, and the last one for an
// account without a second factor.
func (s *Service) Password(name, password, client, device string) (*Grant, error) {
	name = Name(name)
	if err := s.allowed(name, client); err != nil {
		return nil, err
	}
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	u := state.Find(name)
	encoded := ""
	if u != nil && !u.Disabled {
		encoded = u.Password
	}
	fits := false
	if err := s.slow(func() { fits = passwordFits(encoded, password) }); err != nil {
		return nil, err
	}
	if !fits {
		s.failed(name, client, u != nil)
		known := "unknown name"
		if u != nil {
			known = u.Name
		}
		s.Store.Note("sign-in-failed", known, "", "password")
		return nil, ErrDenied
	}
	if u.TOTP != nil {
		ticket := randomHex(32)
		s.mu.Lock()
		defer s.mu.Unlock()
		now := s.now()
		for key, one := range s.halfway {
			if !now.Before(one.expires) || len(s.halfway) >= maxHalf {
				delete(s.halfway, key)
			}
		}
		s.halfway[tokenHash(ticket)] = &half{user: u.ID, device: device, epoch: u.Epoch, expires: now.Add(halfLife)}
		return &Grant{Ticket: ticket}, nil
	}
	return s.enter(u.ID, u.Epoch, "password", client, device, func(*User) bool { return true })
}

// Second checks an app's code or a recovery code for a ticket of Password.
func (s *Service) Second(ticket, code, client string) (*Grant, error) {
	key := tokenHash(ticket)
	s.mu.Lock()
	h := s.halfway[key]
	if h != nil {
		h.tries++
		if h.tries > freeTries || !s.now().Before(h.expires) {
			delete(s.halfway, key)
			h = nil
		}
	}
	s.mu.Unlock()
	if h == nil {
		return nil, ErrDenied
	}
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	u := state.byID(h.user)
	if u == nil {
		return nil, ErrDenied
	}
	if err := s.allowed(u.Name, client); err != nil {
		return nil, err
	}
	method := "password and code"
	grant, err := s.enter(h.user, h.epoch, method, client, h.device, func(u *User) bool {
		return u.TOTP == nil || u.TOTP.use(code, s.now()) || u.TOTP.recover(code)
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.halfway, key)
	s.mu.Unlock()
	return grant, nil
}

// enter opens a session if proof still holds while the files are locked, so that
// a one-time code or a counter cannot be used twice at the same moment.
func (s *Service) enter(id string, epoch int, method, client, device string, proof func(*User) bool) (*Grant, error) {
	var grant *Grant
	name := ""
	err := s.Store.Update(func(state *State) error {
		u := state.byID(id)
		if u == nil {
			return ErrDenied
		}
		name = u.Name
		if u.Disabled || epoch != 0 && u.Epoch != epoch || !proof(u) {
			return ErrDenied
		}
		grant = s.open(state, u, method, device)
		return nil
	})
	if errors.Is(err, ErrDenied) {
		if method != "passkey" { // nobody guesses a signature
			s.failed(name, client, true)
		}
		s.Store.Note("sign-in-failed", name, "", method)
	}
	if err != nil {
		return nil, err
	}
	s.succeeded(name)
	s.Store.Note("signed-in", name, "", method)
	return grant, nil
}

// Enroll sets a password with a one-time code of the owner or an admin.
func (s *Service) Enroll(name, code, password, client, device string) (*Grant, error) {
	name = Name(name)
	if err := s.allowed(name, client); err != nil {
		return nil, err
	}
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	fits := func(u *User) bool {
		return u != nil && u.Open(s.now()) && same(u.Invite.Hash, hashCode(code))
	}
	if u := state.Find(name); !fits(u) {
		s.failed(name, client, u != nil)
		return nil, ErrDenied
	}
	if err := checkPassword(name, password); err != nil {
		return nil, err
	}
	var encoded string
	if err := s.slow(func() { encoded, err = hashPassword(password) }); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	var grant *Grant
	err = s.Store.Update(func(state *State) error {
		u := state.Find(name)
		if !fits(u) {
			return ErrDenied
		}
		u.Password, u.Invite = encoded, nil
		state.end(u)
		if u.TOTP == nil { // a reset that kept the second factor still asks for it
			grant = s.open(state, u, "one-time code", device)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.succeeded(name)
	s.Store.Note("password-set", name, "", "one-time code")
	if grant == nil {
		grant = &Grant{}
	}
	return grant, nil
}

// Principal is who a request comes from, as the files have it at that moment.
type Principal struct {
	ID, Name string
	Role     Role
	CSRF     string
	Method   string
	Proved   bool // signed in or confirmed within the last minutes
	epoch    int
	session  string
	every    bool
	projects []Project
}

// Sees says whether the person may see a registered project.
func (p *Principal) Sees(slug, root string) bool {
	return sees(p.Role, p.every, p.projects, slug, root)
}

// All says that no project is kept from the person.
func (p *Principal) All() bool { return p.Role == Admin || p.Role == Viewer && p.every }

// Resolve finds the session of a cookie, or nil. touch says that a person did
// something, which keeps an idle session open; a page that refreshes itself does
// not.
func (s *Service) Resolve(token string, touch bool) (*Principal, error) {
	if !hexText(token, 64) {
		return nil, nil
	}
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	hash, now := tokenHash(token), s.now()
	for i := range state.Sessions {
		one := &state.Sessions[i]
		if !same(one.Hash, hash) {
			continue
		}
		u := state.alive(one, now)
		if u == nil {
			return nil, nil
		}
		if touch && now.Sub(one.Seen) > 5*time.Minute {
			s.Store.Update(func(state *State) error {
				for i := range state.Sessions {
					if state.Sessions[i].Hash == hash {
						state.Sessions[i].Seen = now.UTC().Truncate(time.Second)
					}
				}
				return nil
			})
		}
		return &Principal{ID: u.ID, Name: u.Name, Role: u.Role, CSRF: csrf(token), Method: one.Method,
			Proved: now.Sub(one.Proved) < proofLife, epoch: u.Epoch, session: hash, every: u.Every, projects: u.Projects}, nil
	}
	return nil, nil
}

// Vouched makes a principal of the account with a verified email. secret keeps
// its form token from being worked out.
func (s *Service) Vouched(email, secret string) (*Principal, error) {
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	u := state.ByEmail(email)
	if u == nil {
		return nil, nil
	}
	return &Principal{ID: u.ID, Name: u.Name, Role: u.Role, CSRF: csrf(secret + "\x00" + u.ID + "\x00" + strconv.Itoa(u.Epoch)), Method: "trusted sign-in", epoch: u.Epoch, every: u.Every, projects: u.Projects}, nil
}

// Same is true while p may still do what it could when it was made: the session
// is there, and the account, its role and its sign-ins have not changed.
func (s *Service) Same(p *Principal) bool {
	state, err := s.Store.State()
	if err != nil || p == nil {
		return false
	}
	u := state.byID(p.ID)
	if u == nil || u.Disabled || u.Role != p.Role || u.Epoch != p.epoch {
		return false
	}
	if p.session == "" {
		return true // the assertion has an end of its own
	}
	now := s.now()
	return slices.ContainsFunc(state.Sessions, func(one Session) bool { return one.Hash == p.session && state.alive(&one, now) != nil })
}

// SignOut ends the session of p.
func (s *Service) SignOut(p *Principal) error {
	if p.session == "" {
		return nil
	}
	s.Store.Note("signed-out", p.Name, "", "")
	return s.Store.Update(func(state *State) error {
		state.Sessions = slices.DeleteFunc(state.Sessions, func(one Session) bool { return one.Hash == p.session })
		return nil
	})
}

// ── the account's own settings ───────────────────────────────────────────────

func (s *Service) own(p *Principal, change func(*State, *User) error) error {
	if !p.Proved {
		return ErrUnproved
	}
	return s.Store.Update(func(state *State) error {
		u := state.byID(p.ID)
		if u == nil || u.Disabled || u.Epoch != p.epoch {
			return ErrDenied
		}
		return change(state, u)
	})
}

// Confirm marks a session as proved again with the account's password.
func (s *Service) Confirm(p *Principal, password, code, client string) error {
	if p.session == "" {
		return Problem("sign in here with a password or a passkey first")
	}
	if err := s.allowed(p.Name, client); err != nil {
		return err
	}
	state, err := s.Store.State()
	if err != nil {
		return err
	}
	u := state.byID(p.ID)
	if u == nil {
		return ErrDenied
	}
	fits := false
	if err := s.slow(func() { fits = passwordFits(u.Password, password) }); err != nil {
		return err
	}
	if fits {
		err = s.Store.Update(func(state *State) error {
			u := state.byID(p.ID)
			if u == nil || u.Epoch != p.epoch || u.TOTP != nil && !u.TOTP.use(code, s.now()) && !u.TOTP.recover(code) {
				return ErrDenied
			}
			return prove(state, p, s.now())
		})
	}
	if !fits || errors.Is(err, ErrDenied) {
		s.failed(p.Name, client, true)
		return ErrDenied
	}
	if err == nil {
		s.succeeded(p.Name)
	}
	return err
}

func prove(state *State, p *Principal, now time.Time) error {
	for i := range state.Sessions {
		if state.Sessions[i].Hash == p.session {
			state.Sessions[i].Proved = now.UTC().Truncate(time.Second)
			return nil
		}
	}
	return ErrDenied
}

// ChangePassword signs every other browser out and gives this one a new session.
func (s *Service) ChangePassword(p *Principal, password, device string) (*Grant, error) {
	if !p.Proved {
		return nil, ErrUnproved
	}
	if err := checkPassword(p.Name, password); err != nil {
		return nil, err
	}
	var encoded string
	var err error
	if e := s.slow(func() { encoded, err = hashPassword(password) }); e != nil || err != nil {
		return nil, errors.Join(e, err)
	}
	var grant *Grant
	err = s.own(p, func(state *State, u *User) error {
		u.Password, u.Invite = encoded, nil
		state.end(u)
		grant = s.open(state, u, p.Method, device)
		return nil
	})
	if err == nil {
		s.Store.Note("password-changed", p.Name, p.Name, "")
	}
	return grant, err
}

// NewTOTP proposes a secret. Nothing is saved until ConfirmTOTP has a code for it.
func (s *Service) NewTOTP(p *Principal, o *Origin) (secret, link string, err error) {
	if !p.Proved {
		return "", "", ErrUnproved
	}
	secret = totpText.EncodeToString(randomBytes(20))
	return secret, totpLink(secret, p.Name, o.Host), nil
}

// ConfirmTOTP turns the second factor on and returns the recovery codes, once.
func (s *Service) ConfirmTOTP(p *Principal, secret, code string) ([]string, error) {
	raw, err := totpText.DecodeString(secret)
	if err != nil || len(raw) != 20 {
		return nil, Problem("start again: that key is not valid")
	}
	codes := make([]string, 10)
	hashes := make([]string, len(codes))
	for i := range codes {
		codes[i] = randomCode(4, 4)
		hashes[i] = hashCode(codes[i])
	}
	err = s.own(p, func(_ *State, u *User) error {
		if u.Password == "" {
			return Problem("set a password first: the code comes after it")
		}
		t := &TOTP{Secret: secret, Recovery: hashes}
		if !t.use(code, s.now()) {
			return Problem("that code does not fit; check the clock of your phone")
		}
		u.TOTP = t
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.Store.Note("second-factor-on", p.Name, p.Name, "")
	return codes, nil
}

// DropTOTP turns the second factor off.
func (s *Service) DropTOTP(p *Principal) error {
	err := s.own(p, func(_ *State, u *User) error { u.TOTP = nil; return nil })
	if err == nil {
		s.Store.Note("second-factor-off", p.Name, p.Name, "")
	}
	return err
}

// ── passkeys ─────────────────────────────────────────────────────────────────

// A challenge carries its own end and purpose under a signature of this process,
// so anybody may ask for as many as they like and none takes up room.
func (s *Service) ask(kind, user string) string {
	raw := binary.BigEndian.AppendUint64(randomBytes(16), uint64(s.now().Add(halfLife).Unix()))
	return b64.EncodeToString(append(raw, s.seal(raw, kind, user)...))
}

func (s *Service) seal(raw []byte, kind, user string) []byte {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(raw)
	mac.Write([]byte(kind + "\x00" + user))
	return mac.Sum(nil)
}

// answered returns the challenge that the browser's own data names, if it is one
// of ours, for this purpose, in time and not used yet.
func (s *Service) answered(client, kind, user string) string {
	var fields struct {
		Challenge string `json:"challenge"`
	}
	// Only to know which one it is. The strict check of the same bytes comes
	// with the signature and compares this very challenge.
	if json.Unmarshal(webDecode(client, 4096), &fields) != nil {
		return ""
	}
	raw := webDecode(fields.Challenge, 24+sha256.Size)
	if len(raw) != 24+sha256.Size || !hmac.Equal(raw[24:], s.seal(raw[:24], kind, user)) ||
		s.now().Unix() >= int64(binary.BigEndian.Uint64(raw[16:24])) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, used := s.spent[fields.Challenge]; used {
		return ""
	}
	return fields.Challenge
}

// spend uses a challenge up once a signature over it was good. It is false for
// the second of two at the same moment.
func (s *Service) spend(challenge string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, end := range s.spent {
		if now.After(end) {
			delete(s.spent, key)
		}
	}
	if _, used := s.spent[challenge]; used {
		return false
	}
	s.spent[challenge] = now.Add(halfLife)
	return true
}

// PasskeyChallenge starts a sign-in with a passkey. It names no account.
func (s *Service) PasskeyChallenge() string { return s.ask("get", "") }

// PasskeySignIn ends it.
func (s *Service) PasskeySignIn(a *Asserted, o *Origin, client, device string) (*Grant, error) {
	challenge := s.answered(a.Client, "get", "")
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	var owner string
	for _, u := range state.Users {
		if slices.ContainsFunc(u.Passkeys, func(p Passkey) bool { return p.ID == a.ID }) {
			owner = u.ID
		}
	}
	if challenge == "" || owner == "" || a.User != b64.EncodeToString([]byte(owner)) {
		return nil, ErrDenied
	}
	grant, err := s.enter(owner, 0, "passkey", client, device, func(u *User) bool {
		for i := range u.Passkeys {
			if u.Passkeys[i].ID == a.ID {
				return a.verify(&u.Passkeys[i], challenge, o, s.now()) && s.spend(challenge)
			}
		}
		return false
	})
	return grant, err
}

// ConfirmPasskey marks a session as proved again with one of its passkeys.
func (s *Service) ConfirmPasskey(p *Principal, a *Asserted, o *Origin) error {
	challenge := s.answered(a.Client, "get", "")
	if challenge == "" || p.session == "" || a.User != b64.EncodeToString([]byte(p.ID)) {
		return ErrDenied
	}
	return s.Store.Update(func(state *State) error {
		u := state.byID(p.ID)
		if u == nil || u.Epoch != p.epoch {
			return ErrDenied
		}
		for i := range u.Passkeys {
			if u.Passkeys[i].ID == a.ID && a.verify(&u.Passkeys[i], challenge, o, s.now()) && s.spend(challenge) {
				return prove(state, p, s.now())
			}
		}
		return ErrDenied
	})
}

// NewPasskey is what the browser needs to make a passkey.
type NewPasskey struct {
	Challenge string   `json:"challenge"`
	RPID      string   `json:"rp"`
	User      string   `json:"user"`
	Name      string   `json:"name"`
	Known     []string `json:"known"`
}

// BeginPasskey starts adding a passkey to the account of p.
func (s *Service) BeginPasskey(p *Principal, o *Origin) (*NewPasskey, error) {
	if !p.Proved {
		return nil, ErrUnproved
	}
	state, err := s.Store.State()
	if err != nil {
		return nil, err
	}
	u := state.byID(p.ID)
	if u == nil {
		return nil, ErrDenied
	}
	n := &NewPasskey{RPID: o.RPID, User: b64.EncodeToString([]byte(u.ID)), Name: u.Name, Known: []string{}}
	for _, one := range u.Passkeys {
		n.Known = append(n.Known, one.ID)
	}
	n.Challenge = s.ask("create", u.ID)
	return n, nil
}

// AddPasskey ends it.
func (s *Service) AddPasskey(p *Principal, c *Created, o *Origin) error {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		name = "Passkey"
	}
	if !printable(name, 60) {
		return Problem("a passkey's name is at most 60 letters")
	}
	challenge := s.answered(c.Client, "create", p.ID)
	if challenge == "" {
		return Problem("that took too long; try again")
	}
	key := c.verify(challenge, o)
	if key == nil || !s.spend(challenge) {
		return Problem("this passkey cannot be used: it needs a device that checks its owner")
	}
	key.Name, key.Created = name, s.now().UTC().Truncate(time.Second)
	err := s.own(p, func(state *State, u *User) error {
		if len(u.Passkeys) >= maxPasskeys {
			return Problem("ten passkeys are the most for one account")
		}
		for _, other := range state.Users {
			if slices.ContainsFunc(other.Passkeys, func(one Passkey) bool { return one.ID == key.ID }) {
				return Problem("that passkey is already in use")
			}
		}
		u.Passkeys = append(u.Passkeys, *key)
		return nil
	})
	if err == nil {
		s.Store.Note("passkey-added", p.Name, p.Name, "")
	}
	return err
}

// DropPasskey removes one of the account's own passkeys.
func (s *Service) DropPasskey(p *Principal, id string) error {
	err := s.own(p, func(state *State, u *User) error {
		n := len(u.Passkeys)
		u.Passkeys = slices.DeleteFunc(u.Passkeys, func(one Passkey) bool { return one.ID == id })
		if len(u.Passkeys) == n {
			return Problem("that passkey is not there any more")
		}
		if !u.Ready() && (u.Email == "" || state.Config.Trusted == nil) {
			return Problem("set a password first, or nobody can sign in to this account")
		}
		return nil
	})
	if err == nil {
		s.Store.Note("passkey-removed", p.Name, p.Name, "")
	}
	return err
}

// SignOutOthers ends every other session of the account.
func (s *Service) SignOutOthers(p *Principal) error {
	return s.Store.Update(func(state *State) error {
		state.Sessions = slices.DeleteFunc(state.Sessions, func(one Session) bool { return one.User == p.ID && one.Hash != p.session })
		return nil
	})
}

// Session says whether one is the session that p came with.
func (p *Principal) Session(one *Session) bool { return p.session != "" && one.Hash == p.session }
