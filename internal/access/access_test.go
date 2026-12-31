package access

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const goodPassword = "correct horse battery"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fastHash stands in for hashPassword's cost: the format allows fewer rounds.
var fastHash = func() string {
	salt := bytes.Repeat([]byte{7}, 16)
	return "pbkdf2-sha256$100000$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(derive(goodPassword, salt, 100_000))
}()

func fixture(t *testing.T) (*Service, *clock) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "talos")
	c := &clock{t: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	store := Open(home)
	store.now = c.now
	if err := store.Update(func(s *State) error {
		s.Config.URL = "https://talos.example.test"
		for name, role := range map[string]Role{"ann": Admin, "vic": Viewer} {
			u, err := s.Add(name, name+"@example.test", role, c.now())
			if err != nil {
				return err
			}
			u.Password = fastHash
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return NewService(store), c
}

func login(t *testing.T, s *Service, name string) (*Principal, string) {
	t.Helper()
	g, err := s.Password(name, goodPassword, "", "Firefox")
	if err != nil || g.Token == "" {
		t.Fatalf("sign-in: %v %v", g, err)
	}
	p, err := s.Resolve(g.Token, true)
	if err != nil || p == nil {
		t.Fatal("no principal", err)
	}
	return p, g.Token
}

func TestOrigin(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"https://talos.example.test": "talos.example.test", "https://Talos.Example.test/": "talos.example.test",
		"https://talos.example.test:443": "talos.example.test", "https://talos.example.test:8443": "talos.example.test:8443",
		"http://talos.localhost:7499": "talos.localhost:7499",
		"http://talos.example.test":   "", "https://127.0.0.1": "", "https://localhost": "", "http://localhost:7410": "",
		"https://talos.localhost": "", "http://talos.localhost": "", "https://a.test/x": "", "https://a.test?x": "", "https://u@a.test": "",
		"https://a.test:0": "", "https://a.test:": "", "//a.test": "", "": "", "https://[::1]": "", "https://1.2.3.4:99": "", "https://a..test": "",
	} {
		o, err := ParseOrigin(text)
		if want == "" {
			if err == nil {
				t.Errorf("%s: accepted as %+v", text, o)
			}
		} else if err != nil || o.Host != want {
			t.Errorf("%s: %+v %v", text, o, err)
		}
	}
}

func TestPasswords(t *testing.T) {
	t.Parallel()
	encoded, err := hashPassword(goodPassword)
	if err != nil || !strings.HasPrefix(encoded, "pbkdf2-sha256$600000$") {
		t.Fatal(encoded, err)
	}
	if !passwordFits(encoded, goodPassword) || passwordFits(encoded, goodPassword+" ") || passwordFits("", "") || passwordFits("", "anything at all") {
		t.Fatal("password check")
	}
	for _, bad := range []string{"plain", "pbkdf2-sha256$1$AAAA$AAAA", "pbkdf2-sha256$99999999999$" + encoded[21:], strings.Replace(encoded, "600000", "1000", 1)} {
		if passwordFits(bad, goodPassword) {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, weak := range []string{"short", "aaaaaaaaaaaaaaaa", "Password1234!", "annabel-1234", strings.Repeat("long enough ", 30), "\xff\xfe invalid utf8 here"} {
		if checkPassword("annabel", weak) == nil {
			t.Errorf("weak password accepted: %q", weak)
		}
	}
}

// RFC 6238, appendix B, the last six of its eight digits.
func TestTOTPVectors(t *testing.T) {
	t.Parallel()
	secret := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpCode(secret, at/30); got != want {
			t.Errorf("%d: %s, want %s", at, got, want)
		}
	}
	one := &TOTP{Secret: totpText.EncodeToString(secret)}
	now := time.Unix(1111111111, 0)
	if one.use("050472", now) || !one.use("050 471", now) || one.use("050471", now) || one.use("081804", now) {
		t.Error("a code works once, and an older one not after it")
	}
	if one.use("", now.Add(time.Hour)) {
		t.Error("empty code")
	}
}

func TestSignInSessionsAndLimits(t *testing.T) {
	t.Parallel()
	s, c := fixture(t)
	for _, try := range [][2]string{{"ann", "wrong wrong wrong"}, {"nobody", goodPassword}, {"", ""}} {
		if _, err := s.Password(try[0], try[1], "", ""); !errors.Is(err, ErrDenied) {
			t.Errorf("%v: %v", try, err)
		}
	}
	p, token := login(t, s, " ANN ")
	if p.Role != Admin || !p.Proved || p.CSRF == "" || !s.Same(p) {
		t.Fatalf("%+v", p)
	}
	raw, _ := os.ReadFile(filepath.Join(s.Store.Dir(), sessionsFile))
	if bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte(p.CSRF)) {
		t.Error("the session file holds the token")
	}
	if one, _ := s.Resolve(tokenHash(token), true); one != nil {
		t.Error("the stored hash works as a token")
	}
	c.add(11 * time.Minute)
	if one, _ := s.Resolve(token, false); one == nil || one.Proved {
		t.Error("proof does not run out")
	}
	// A page that refreshes itself does not keep an admin signed in.
	for range 11 {
		c.add(10 * time.Minute)
		s.Resolve(token, false)
	}
	if one, _ := s.Resolve(token, false); one != nil || s.Same(p) {
		t.Error("idle session still open")
	}
	_, token = login(t, s, "ann")
	for range 12 * 60 / 50 {
		c.add(50 * time.Minute)
		if one, _ := s.Resolve(token, true); one == nil {
			t.Fatal("used session closed early")
		}
	}
	c.add(20 * time.Minute)
	if one, _ := s.Resolve(token, true); one != nil {
		t.Error("session outlives its life")
	}
}

func TestChangesEndSessions(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*State, *User) error{
		"role":     func(s *State, u *User) error { return s.SetRole(u, Admin) },
		"disable":  func(s *State, u *User) error { return s.SetDisabled(u, true) },
		"remove":   func(s *State, u *User) error { return s.Remove(u) },
		"reset":    func(s *State, u *User) error { s.Reset(u, false, s.Users[0].Created); return nil },
		"password": func(s *State, u *User) error { return s.SetPassword(u, "another good password") },
		"sign out": func(s *State, u *User) error { s.SignOut(u); return nil },
		"email":    func(s *State, u *User) error { return s.SetEmail(u, "new@example.test") },
		"projects": func(s *State, u *User) error { return s.SetProjects(u, false, []Project{{"acme/shop", "/src/shop"}}) },
	} {
		s, _ := fixture(t)
		p, token := login(t, s, "vic")
		v, err := s.Vouched("Vic@example.test", "k")
		if err != nil || v == nil || !s.Same(v) {
			t.Fatal(name, err)
		}
		// Another process, as the command on this machine is.
		if err := Open(s.Store.home).Update(func(st *State) error { return change(st, st.Find("vic")) }); err != nil {
			t.Fatal(name, err)
		}
		if one, _ := s.Resolve(token, true); one != nil || s.Same(p) || s.Same(v) {
			t.Errorf("%s: the old sign-in still works", name)
		}
	}
}

func TestLastAdminStays(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	for name, change := range map[string]func(*State, *User) error{
		"role":    func(s *State, u *User) error { return s.SetRole(u, Viewer) },
		"disable": func(s *State, u *User) error { return s.SetDisabled(u, true) },
		"remove":  func(s *State, u *User) error { return s.Remove(u) },
	} {
		if err := s.Store.Update(func(st *State) error { return change(st, st.Find("ann")) }); err == nil {
			t.Error(name, "removed the last admin")
		}
	}
	if st, err := s.Store.State(); err != nil || st.Find("ann").Role != Admin || st.Find("ann").Epoch != 1 {
		t.Error("a refused change was saved")
	}
}

func TestThrottle(t *testing.T) {
	t.Parallel()
	s, c := fixture(t)
	wrong := func(name string) error {
		_, err := s.Password(name, "wrong wrong wrong", "", "")
		return err
	}
	var slow *Throttled
	for _, name := range []string{"ann", "nobody"} { // the same for both
		for range freeTries {
			if err := wrong(name); !errors.Is(err, ErrDenied) {
				t.Fatal(err)
			}
		}
		if err := wrong(name); !errors.As(err, &slow) || slow.Retry != 5*time.Second {
			t.Fatal(name, err)
		}
	}
	if _, err := s.Password("ann", goodPassword, "", ""); !errors.As(err, &slow) {
		t.Error("the right password got through while waiting")
	}
	login(t, s, "vic") // others are not held up
	c.add(6 * time.Second)
	wrong("ann")
	if err := wrong("ann"); !errors.As(err, &slow) || slow.Retry <= 5*time.Second {
		t.Error("the wait does not grow", err)
	}
	// Any number of made-up names takes bounded room and forgets no account.
	for range maxAttempts + 500 {
		s.failed(randomHex(8), "", false)
	}
	if len(s.attempts) > maxAttempts+1 {
		t.Error("attempts grow without a bound:", len(s.attempts))
	}
	if _, err := s.Password("ann", goodPassword, "", ""); !errors.As(err, &slow) {
		t.Error("made-up names cleared the wait of a real one")
	}
	c.add(20 * time.Minute)
	login(t, s, "ann")
	for i := range fromFailures {
		s.failed("name"+string(rune('a'+i)), "192.0.2.7", false)
	}
	if err := s.allowed("vic", "192.0.2.7"); !errors.As(err, &slow) {
		t.Error("one address may go on")
	}
	if s.allowed("vic", "192.0.2.8") != nil {
		t.Error("another address may not")
	}
}

func TestSecondFactor(t *testing.T) {
	t.Parallel()
	s, c := fixture(t)
	p, _ := login(t, s, "ann")
	o, _ := ParseOrigin("https://talos.example.test")
	secret, link, err := s.NewTOTP(p, o)
	if err != nil || !strings.HasPrefix(link, "otpauth://totp/Talos%20%28talos.example.test%29:ann?secret="+secret) {
		t.Fatal(link, err)
	}
	raw, _ := totpText.DecodeString(secret)
	code := func() string { return totpCode(raw, c.now().Unix()/30) }
	if _, err := s.ConfirmTOTP(p, secret, "000000"); err == nil {
		t.Fatal("turned on with a wrong code")
	}
	codes, err := s.ConfirmTOTP(p, secret, code())
	if err != nil || len(codes) != 10 {
		t.Fatal(err)
	}
	ticket := func() string {
		g, err := s.Password("ann", goodPassword, "", "")
		if err != nil || g.Token != "" || g.Ticket == "" {
			t.Fatalf("%+v %v", g, err)
		}
		return g.Ticket
	}
	if _, err := s.Second(ticket(), code(), ""); !errors.Is(err, ErrDenied) {
		t.Error("the code that turned it on worked again")
	}
	c.add(time.Minute)
	one := ticket()
	g, err := s.Second(one, code(), "")
	if err != nil || g.Token == "" {
		t.Fatal(err)
	}
	if _, err := s.Second(one, codes[1], ""); !errors.Is(err, ErrDenied) {
		t.Error("a ticket worked twice")
	}
	if g, err := s.Second(ticket(), strings.ToLower(codes[0]), ""); err != nil || g.Token == "" {
		t.Error("recovery code", err)
	}
	if _, err := s.Second(ticket(), codes[0], ""); !errors.Is(err, ErrDenied) {
		t.Error("a recovery code worked twice")
	}
	files, _ := os.ReadFile(filepath.Join(s.Store.Dir(), usersFile))
	for _, one := range codes {
		if bytes.Contains(files, []byte(one)) || bytes.Contains(files, []byte(strings.ReplaceAll(one, "-", ""))) {
			t.Error("a recovery code is stored as it is")
		}
	}
	late := ticket()
	c.add(6 * time.Minute)
	if _, err := s.Second(late, codes[2], ""); !errors.Is(err, ErrDenied) {
		t.Error("an old ticket worked")
	}
	// The same code from two browsers at one moment lets one of them in.
	a, b := ticket(), ticket()
	now := code()
	var in int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, one := range []string{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Second(one, now, ""); err == nil {
				mu.Lock()
				in++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if in != 1 {
		t.Error("one code let in", in)
	}
}

func TestEnrollAndReset(t *testing.T) {
	t.Parallel()
	s, c := fixture(t)
	var code string
	reset := func(keep bool) {
		if err := s.Store.Update(func(st *State) error { code = st.Reset(st.Find("vic"), keep, c.now()); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	_, token := login(t, s, "vic")
	reset(false)
	if one, _ := s.Resolve(token, true); one != nil {
		t.Error("a reset leaves sessions open")
	}
	if _, err := s.Password("vic", goodPassword, "", ""); !errors.Is(err, ErrDenied) {
		t.Error("the old password still works")
	}
	if _, err := s.Enroll("vic", "WRONG-WRONG-WRONG-WRONG", "a brand new password", "", ""); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
	if _, err := s.Enroll("ann", code, "a brand new password", "", ""); !errors.Is(err, ErrDenied) {
		t.Error("a code of one account worked for another")
	}
	var problem Problem
	if _, err := s.Enroll("vic", code, "short", "", ""); !errors.As(err, &problem) {
		t.Error(err)
	}
	files, _ := os.ReadFile(filepath.Join(s.Store.Dir(), usersFile))
	if bytes.Contains(files, []byte(code)) {
		t.Error("the one-time code is stored as it is")
	}
	if g, err := s.Enroll("vic", strings.ToLower(code), "a brand new password", "", ""); err != nil || g.Token == "" {
		t.Fatal(err)
	}
	if _, err := s.Enroll("vic", code, "a brand new password", "", ""); !errors.Is(err, ErrDenied) {
		t.Error("a code worked twice")
	}
	reset(false)
	c.add(25 * time.Hour)
	if _, err := s.Enroll("vic", code, "a brand new password", "", ""); !errors.Is(err, ErrDenied) {
		t.Error("an old code worked")
	}
	audit, _ := os.ReadFile(filepath.Join(s.Store.Dir(), auditFile))
	for _, secret := range []string{code, goodPassword, "a brand new password", token} {
		if bytes.Contains(audit, []byte(secret)) {
			t.Error("the record holds a secret")
		}
	}
}

func TestFilesFailClosed(t *testing.T) {
	t.Parallel()
	files := func(s *Service, name string) string { return filepath.Join(s.Store.Dir(), name) }
	for name, spoil := range map[string]func(*Service) error{
		"open to others": func(s *Service) error { return os.Chmod(files(s, usersFile), 0644) },
		"folder open":    func(s *Service) error { return os.Chmod(s.Store.Dir(), 0755) },
		"home writable":  func(s *Service) error { return os.Chmod(s.Store.home, 0777) },
		"broken":         func(s *Service) error { return os.WriteFile(files(s, configFile), []byte("{"), 0600) },
		"repeated key": func(s *Service) error {
			return os.WriteFile(files(s, configFile), []byte(`{"version":1,"public":{"enabled":false,"enabled":true}}`), 0600)
		},
		"unknown key": func(s *Service) error {
			return os.WriteFile(files(s, configFile), []byte(`{"version":1,"public":{"enabled":true},"open":1}`), 0600)
		},
		"trailing": func(s *Service) error {
			return os.WriteFile(files(s, configFile), []byte(`{"version":1,"public":{"enabled":false}} {}`), 0600)
		},
		"newer": func(s *Service) error {
			return os.WriteFile(files(s, configFile), []byte(`{"version":2,"public":{"enabled":false}}`), 0600)
		},
		"role not known": func(s *Service) error {
			return os.WriteFile(files(s, usersFile), []byte(`{"version":1,"users":[{"id":"00112233445566778899aabbccddeeff","name":"x","role":"owner","epoch":1,"created":"2026-12-27T00:00:00Z"}]}`), 0600)
		},
		"a link": func(s *Service) error {
			return errors.Join(os.Rename(files(s, usersFile), files(s, "x")), os.Symlink("x", files(s, usersFile)))
		},
		"a second name": func(s *Service) error { return os.Link(files(s, usersFile), files(s, "y")) },
		"a named pipe": func(s *Service) error {
			return errors.Join(os.Remove(files(s, configFile)), mkfifo(files(s, configFile)))
		},
	} {
		s, _ := fixture(t)
		p, token := login(t, s, "ann")
		if err := spoil(s); err != nil {
			t.Fatal(name, err)
		}
		if st, err := s.Store.State(); err == nil {
			t.Errorf("%s: read as %+v", name, st.Config)
		}
		if one, _ := s.Resolve(token, true); one != nil || s.Same(p) {
			t.Errorf("%s: still signed in", name)
		}
		if err := s.Store.Update(func(*State) error { return nil }); err == nil {
			t.Errorf("%s: overwritten", name)
		}
		os.Chmod(s.Store.home, 0700)
	}
	// No files at all: nobody, nothing public, no address.
	st, err := Open(filepath.Join(t.TempDir(), "none")).State()
	if err != nil || st.Config.URL != "" || st.Config.Public.Enabled || len(st.Users) != 0 {
		t.Error(st, err)
	}
	s, _ := fixture(t)
	for _, name := range []string{configFile, usersFile, sessionsFile, lockFile} {
		if name == sessionsFile {
			login(t, s, "vic")
		}
		if info, err := os.Stat(files(s, name)); err != nil || info.Mode().Perm() != 0600 {
			t.Error(name, info, err)
		}
	}
}

func TestPublicNeedsBoth(t *testing.T) {
	t.Parallel()
	st := &State{Config: Config{Version: 1, Public: Public{Projects: []Approved{{Slug: "acme/shop", Root: "/x"}}}}}
	if st.Approve("acme/shop") != nil {
		t.Error("in the list, but public is off")
	}
	st.Config.Public.Enabled = true
	if st.Approve("acme/shop") == nil || st.Approve("acme/other") != nil || st.Approve("acme/SHOP") != nil {
		t.Error("list")
	}
	for _, bad := range []Approved{{Slug: "../x", Root: "/x"}, {Slug: "a/b", Root: "x"}, {Slug: "a/b", Root: "/x/../y"}, {Slug: "a/b", Root: "/x", Name: "a\nb"}} {
		c := Config{Version: 1, Public: Public{Projects: []Approved{bad}}}
		if c.check() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestConcurrentChanges(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := s.Store
			if i%2 == 0 {
				store = Open(s.Store.home)
			}
			if err := store.Update(func(st *State) error {
				_, err := st.Add("user"+string(rune('a'+i)), "", Viewer, time.Now())
				return err
			}); err != nil {
				t.Error(err)
			}
			s.Store.State()
		}()
	}
	wg.Wait()
	if st, err := s.Store.State(); err != nil || len(st.Users) != 22 {
		t.Error(len(st.Users), err)
	}
}

func TestCodes(t *testing.T) {
	t.Parallel()
	code := randomCode(5, 4)
	if len(code) != 23 || hashCode(code) != hashCode(" "+strings.ToLower(strings.ReplaceAll(code, "-", " "))) {
		t.Error(code)
	}
	if _, err := hex.DecodeString(hashCode(code)); err != nil {
		t.Error(err)
	}
	var doc usersDoc
	if json.Unmarshal([]byte(`{"version":1}`), &doc) != nil {
		t.Error("doc")
	}
}

func TestViewerProjects(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	set := func(every bool, projects ...Project) error {
		return s.Store.Update(func(st *State) error { return st.SetProjects(st.Find("vic"), every, projects) })
	}
	see := func(name string) *Principal {
		p, _ := login(t, s, name)
		return p
	}
	if p := see("vic"); p.All() || p.Sees("acme/shop", "/src/shop") {
		t.Error("a new viewer sees a project that nobody gave them")
	}
	if p := see("ann"); !p.All() || !p.Sees("acme/shop", "/src/shop") {
		t.Error("an admin does not see everything")
	}
	if err := set(false, Project{"acme/shop", "/src/shop"}, Project{"acme/docs", "/src/docs"}, Project{"acme/shop", "/src/shop"}); err != nil {
		t.Fatal(err)
	}
	p := see("vic")
	if p.All() || !p.Sees("acme/shop", "/src/shop") || !p.Sees("acme/docs", "/src/docs") {
		t.Error("the given projects are not seen")
	}
	// Another checkout that calls itself the same is another project.
	if p.Sees("acme/shop", "/src/evil") || p.Sees("acme/shop", "") || p.Sees("acme/api", "/src/shop") {
		t.Error("the grant opens more than its checkout")
	}
	if err := set(true, Project{"acme/shop", "/src/shop"}); err != nil {
		t.Fatal(err)
	}
	if p := see("vic"); !p.All() || !p.Sees("acme/later", "/src/later") {
		t.Error("every project is not every project")
	}
	for _, bad := range []Project{{"../x", "/src"}, {"a/b", "src"}, {"a/b", "/src/../x"}, {"", "/src"}, {"a/b", ""}} {
		if set(false, bad) == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestInviteFitsOneScope(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*State, *User) error{
		"role":     func(s *State, u *User) error { return s.SetRole(u, Admin) },
		"projects": func(s *State, u *User) error { return s.SetProjects(u, true, nil) },
		"disabled": func(s *State, u *User) error { return s.SetDisabled(u, true) },
		"renewed":  func(s *State, u *User) error { s.NewInvite(u, s.Users[0].Created); return nil },
	} {
		s, _ := fixture(t)
		var code string
		if err := s.Store.Update(func(st *State) error {
			u, err := st.Add("rosa", "", Viewer, s.now())
			if err != nil {
				return err
			}
			if err := st.SetProjects(u, false, []Project{{"acme/docs", "/src/docs"}}); err != nil {
				return err
			}
			code = st.NewInvite(u, s.now())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Store.Update(func(st *State) error { return change(st, st.Find("rosa")) }); err != nil {
			t.Fatal(name, err)
		}
		if _, err := s.Enroll("rosa", code, goodPassword, "", ""); !errors.Is(err, ErrDenied) {
			t.Error(name, "left the old link working:", err)
		}
	}
}

func TestLastAdminWhoCanSignIn(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	remove := func(name string) error {
		return s.Store.Update(func(st *State) error { return st.Remove(st.Find(name)) })
	}
	// Somebody who was only invited, or whose email nobody vouches for, is no way in.
	if err := s.Store.Update(func(st *State) error {
		u, err := st.Add("ben", "ben@example.test", Admin, s.now())
		if err == nil {
			st.NewInvite(u, s.now())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := remove("ann"); !errors.Is(err, errLastAdmin) {
		t.Error("only an invited admin is left:", err)
	}
	if err := s.Store.Update(func(st *State) error { st.Config.Trusted = &Trusted{Team: "acme", Audience: "tag"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.Update(func(st *State) error { return st.SetRole(st.Find("ann"), Viewer) }); err != nil {
		t.Error("the other admin can sign in through the trusted service:", err)
	}
	if err := s.Store.Update(func(st *State) error { return st.SetEmail(st.Find("ben"), "") }); !errors.Is(err, errLastAdmin) {
		t.Error("the last way in was taken away:", err)
	}
}

// Two admins who take each other's role away at the same moment: one of them wins.
func TestLastAdminWithTwoAtOnce(t *testing.T) {
	t.Parallel()
	for round := range 24 {
		s, _ := fixture(t)
		if err := s.Store.Update(func(st *State) error {
			if err := st.SetRole(st.Find("vic"), Admin); err != nil {
				return err
			}
			return st.SetProjects(st.Find("vic"), true, nil)
		}); err != nil {
			t.Fatal(err)
		}
		change := []func(*State, *User) error{
			func(s *State, u *User) error { return s.SetRole(u, Viewer) },
			func(s *State, u *User) error { return s.SetDisabled(u, true) },
			func(s *State, u *User) error { return s.Remove(u) },
		}
		start := make(chan struct{})
		result := make(chan error, 2)
		for i, name := range []string{"ann", "vic"} {
			store := s.Store
			if round%2 == 0 {
				store = Open(s.Store.home) // another process
			}
			go func() {
				<-start
				result <- store.Update(func(st *State) error { return change[(round+i)%3](st, st.Find(name)) })
			}()
		}
		close(start)
		refused := 0
		for range 2 {
			if err := <-result; errors.Is(err, errLastAdmin) {
				refused++
			} else if err != nil {
				t.Fatal(err)
			}
		}
		st, err := s.Store.State()
		if err != nil || st.admins() != 1 || refused != 1 {
			t.Fatal("round", round, "admins left:", st.admins(), "refused:", refused, err)
		}
	}
}
