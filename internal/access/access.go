// Package access holds who may use the dashboard beyond the local operator: the
// one address it may be reached at, the accounts, their sessions and the list of
// projects that the owner has made public.
//
// Everything is kept in private files of the user's Talos home. No checkout,
// profile or projects entry is read here, so a repository has no say in it.
package access

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Role is what an account may do. The zero value opens nothing.
type Role string

const (
	// Viewer reads private projects and their logs, and changes nothing.
	Viewer Role = "viewer"
	// Admin has every control that the local operator has in the browser.
	Admin Role = "admin"
)

func (r Role) valid() bool { return r == Viewer || r == Admin }

// Config is what only the owner decides, on this machine or as an admin.
type Config struct {
	Version int `json:"version"`
	// URL is the one origin, besides this machine's own addresses, at which the
	// dashboard answers. Without it nothing here opens anything.
	URL     string   `json:"url,omitempty"`
	Public  Public   `json:"public"`
	Trusted *Trusted `json:"trusted,omitempty"`
	// ClientHeader names the one header in which the proxy writes a visitor's
	// address. It only spreads the limits on sign-in attempts, never trust.
	ClientHeader string `json:"client_header,omitempty"`
}

// Public needs both: the switch, and the project in the list.
type Public struct {
	Enabled  bool       `json:"enabled"`
	Projects []Approved `json:"projects,omitempty"`
}

// Approved is one project that anybody may see progress of. It names the
// checkout too: another one that calls itself by the same name is not approved.
type Approved struct {
	Slug string `json:"slug"`
	Root string `json:"root"`
	Name string `json:"name,omitempty"` // shown instead of the slug
	// Stages shows how far the changes in progress are as well. Without it
	// visitors see only whether work is going on, and the merges.
	Stages bool `json:"stages,omitempty"`
}

// Label is the name that visitors see.
func (a Approved) Label() string {
	if a.Name != "" {
		return a.Name
	}
	return a.Slug
}

// Trusted is a proxy that signs people in and passes on a signed assertion. Its
// keys are those of dashboard.remote. Team is Cloudflare Access; the others are
// any other issuer. The email in the assertion has to belong to an account.
type Trusted struct {
	// Only refuses every request without a valid assertion, public pages too.
	Only            bool   `json:"only"`
	Team            string `json:"team,omitempty"`
	Issuer          string `json:"issuer,omitempty"`
	Audience        string `json:"aud"`
	CertsURL        string `json:"certs_url,omitempty"`
	AssertionHeader string `json:"assertion_header,omitempty"`
}

// User is one account. There is no way to make one without the owner or an admin.
type User struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Email    string `json:"email,omitempty"`
	Role     Role   `json:"role"`
	Disabled bool   `json:"disabled,omitempty"`
	// Every opens all projects to a viewer, later ones too. Without it Projects
	// does, and an account with neither sees none. An admin sees them all.
	Every    bool      `json:"every,omitempty"`
	Projects []Project `json:"projects,omitempty"`
	Epoch    int       `json:"epoch"` // sessions of an earlier epoch are over
	Password string    `json:"password,omitempty"`
	Invite   *Invite   `json:"invite,omitempty"`
	TOTP     *TOTP     `json:"totp,omitempty"`
	Passkeys []Passkey `json:"passkeys,omitempty"`
	Created  time.Time `json:"created"`
}

// Project is one project that a viewer may see. Like Approved it names the
// checkout too, because a repository can choose what it calls itself.
type Project struct {
	Slug string `json:"slug"`
	Root string `json:"root"`
}

// Sees says whether the account may see a registered project.
func (u *User) Sees(slug, root string) bool {
	return sees(u.Role, u.Every, u.Projects, slug, root)
}

func sees(role Role, every bool, projects []Project, slug, root string) bool {
	return role == Admin || role == Viewer && (every || root != "" && slices.Contains(projects, Project{slug, root}))
}

// scope names what an account may do and see, for an invite that is good for
// exactly that.
func (u *User) scope() string {
	raw, _ := json.Marshal([]any{u.ID, u.Role, u.Role == Admin || u.Every, u.Projects})
	return shortHash(string(raw))
}

// Invite is a one-time code with which the account's owner sets a password. It
// is good for the role and the projects that the account had when it was made.
type Invite struct {
	Hash    string    `json:"hash"`
	Scope   string    `json:"scope"`
	Expires time.Time `json:"expires"`
}

// Open says whether the account's invite still works.
func (u *User) Open(now time.Time) bool {
	return !u.Disabled && u.Invite != nil && u.Invite.Scope == u.scope() && now.Before(u.Invite.Expires)
}

// Ready says whether the account has a password or a passkey of its own.
func (u *User) Ready() bool { return u.Password != "" || len(u.Passkeys) != 0 }

// TOTP is a second factor. The secret has to be readable to check a code, so
// what protects it at rest is the file's mode and the machine's own encryption.
type TOTP struct {
	Secret   string   `json:"secret"`
	Last     int64    `json:"last"` // the last time step used: a code works once
	Recovery []string `json:"recovery,omitempty"`
}

// Session is one signed-in browser. The browser has the token, this has its hash.
type Session struct {
	Hash    string    `json:"hash"`
	User    string    `json:"user"`
	Epoch   int       `json:"epoch"`
	Method  string    `json:"method"`
	Device  string    `json:"device,omitempty"`
	Created time.Time `json:"created"`
	Seen    time.Time `json:"seen"`
	Proved  time.Time `json:"proved"` // when the person last signed in or confirmed
}

// State is everything in the private files at one moment.
type State struct {
	Config   Config
	Users    []User
	Sessions []Session
}

const (
	maxUsers    = 200
	maxSessions = 1000
	maxPerUser  = 30
	maxPasskeys = 10
	maxPublic   = 200
	maxGrants   = 200
	inviteLife  = 24 * time.Hour
	proofLife   = 10 * time.Minute
)

// limits are how long a session lasts at most, and unused.
func limits(role Role) (life, idle time.Duration) {
	if role == Admin {
		return 12 * time.Hour, 2 * time.Hour
	}
	return 7 * 24 * time.Hour, 24 * time.Hour
}

var (
	// ErrDenied is every failed sign-in. It never says what was wrong.
	ErrDenied = errors.New("that did not work: check the name, the password or the code")
	// ErrBusy asks to try again: too many password checks run at once.
	ErrBusy = errors.New("busy, try again in a moment")
	// ErrUnproved asks a signed-in person to confirm who they are.
	ErrUnproved = errors.New("confirm that it is you first")
)

// Throttled is returned instead of checking anything.
type Throttled struct{ Retry time.Duration }

func (t *Throttled) Error() string { return "too many attempts, wait before the next one" }

// Problem is a mistake in what was typed. Its text never repeats the input.
type Problem string

func (p Problem) Error() string { return string(p) }

var (
	userName  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	userEmail = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]{1,64}@[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,250}[a-zA-Z0-9])$")
	dnsName   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])$`)
	header    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	project   = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

// Name is how account names are written and compared.
func Name(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Origin is a checked Config.URL.
type Origin struct {
	URL    string // scheme://host[:port], exactly as a browser writes an Origin
	Host   string // as in the Host header
	RPID   string // the name that passkeys are bound to
	Secure bool
}

// ParseOrigin accepts https://name[:port]. For trying things out on this machine
// it also accepts http://NAME.localhost:PORT, which browsers never send away.
func ParseOrigin(text string) (*Origin, error) {
	bad := Problem("the address must be https://NAME[:PORT], without a path (or http://NAME.localhost:PORT to try it on this machine)")
	u, err := url.Parse(text)
	if err != nil || u.User != nil || u.Opaque != "" || u.Path != "" && u.Path != "/" || strings.ContainsAny(text, "?#") {
		return nil, bad
	}
	name, port := strings.ToLower(u.Hostname()), u.Port()
	if !dnsName.MatchString(name) || len(name) > 253 || net.ParseIP(name) != nil || strings.HasSuffix(u.Host, ":") {
		return nil, bad
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return nil, bad
		}
	}
	local := strings.HasSuffix(name, ".localhost")
	switch {
	case u.Scheme == "https" && !local:
		if port == "443" {
			port = ""
		}
	case u.Scheme == "http" && local && port != "" && port != "80":
	default:
		return nil, bad
	}
	host := name
	if port != "" {
		host += ":" + port
	}
	return &Origin{URL: u.Scheme + "://" + host, Host: host, RPID: name, Secure: u.Scheme == "https"}, nil
}

func printable(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

func namesProject(slug, root string) bool {
	return len(slug) <= 512 && project.MatchString(slug) && filepath.IsLocal(slug) && filepath.IsAbs(root) && filepath.Clean(root) == root
}

func (c *Config) check() error {
	if c.Version != 1 {
		return errors.New("access: config.json has an unknown version")
	}
	if c.URL != "" {
		o, err := ParseOrigin(c.URL)
		if err != nil {
			return err
		}
		if o.URL != c.URL {
			return Problem("access: write the address as " + o.URL)
		}
	}
	if c.ClientHeader != "" && !header.MatchString(c.ClientHeader) {
		return Problem("access: client_header must be one header name")
	}
	if len(c.Public.Projects) > maxPublic {
		return Problem("access: too many public projects")
	}
	seen := map[string]bool{}
	for _, p := range c.Public.Projects {
		if !namesProject(p.Slug, p.Root) || seen[p.Slug] || !printable(p.Name, 80) {
			return Problem("access: a public project needs its own name, its checkout and at most 80 letters to show")
		}
		seen[p.Slug] = true
	}
	return nil
}

func (s *State) check() error {
	if err := s.Config.check(); err != nil {
		return err
	}
	if len(s.Users) > maxUsers || len(s.Sessions) > maxSessions {
		return Problem("access: too many accounts or sessions")
	}
	ids, names, emails := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, u := range s.Users {
		if !hexText(u.ID, 32) || ids[u.ID] || !userName.MatchString(u.Name) || names[u.Name] || !u.Role.valid() || u.Epoch < 1 {
			return errors.New("access: users.json has an account that is not valid")
		}
		if u.Email != "" && (!userEmail.MatchString(u.Email) || u.Email != strings.ToLower(u.Email) || emails[u.Email]) {
			return errors.New("access: users.json has an email that is not valid or is there twice")
		}
		if len(u.Projects) > maxGrants || slices.ContainsFunc(u.Projects, func(g Project) bool { return !namesProject(g.Slug, g.Root) }) {
			return errors.New("access: users.json has an account with projects that are not valid")
		}
		ids[u.ID], names[u.Name], emails[u.Email] = true, true, true
	}
	return nil
}

// Find returns the account with this name, or nil.
func (s *State) Find(name string) *User {
	name = Name(name)
	for i := range s.Users {
		if s.Users[i].Name == name {
			return &s.Users[i]
		}
	}
	return nil
}

func (s *State) byID(id string) *User {
	for i := range s.Users {
		if s.Users[i].ID == id {
			return &s.Users[i]
		}
	}
	return nil
}

// ByEmail returns the enabled account with this address, or nil.
func (s *State) ByEmail(email string) *User {
	email = strings.ToLower(strings.TrimSpace(email))
	for i := range s.Users {
		if email != "" && s.Users[i].Email == email && !s.Users[i].Disabled {
			return &s.Users[i]
		}
	}
	return nil
}

// Approve finds a public project by its slug, or nil. The switch counts too.
func (s *State) Approve(slug string) *Approved {
	if !s.Config.Public.Enabled {
		return nil
	}
	for i := range s.Config.Public.Projects {
		if s.Config.Public.Projects[i].Slug == slug {
			return &s.Config.Public.Projects[i]
		}
	}
	return nil
}

// enters says whether an admin can sign in as things are: somebody who was only
// invited does not count, and neither does an email that no service vouches for.
func (s *State) enters(u *User) bool {
	return u.Role == Admin && !u.Disabled && (u.Ready() || s.Config.Trusted != nil && u.Email != "")
}

func (s *State) admins() int {
	n := 0
	for i := range s.Users {
		if s.enters(&s.Users[i]) {
			n++
		}
	}
	return n
}

// keep makes a change of one account, unless it would leave nobody who can sign
// in as an admin. Update runs one change at a time, so two of them at the same
// moment cannot take the last two admins away.
func (s *State) keep(u *User, change func()) error {
	before, had := *u, s.admins()
	change()
	if had > 0 && s.admins() == 0 {
		*u = before
		return errLastAdmin
	}
	return nil
}

// Add makes an account that cannot sign in yet: it has no password. A viewer sees
// nothing until SetProjects.
func (s *State) Add(name, email string, role Role, now time.Time) (*User, error) {
	name, email = Name(name), strings.ToLower(strings.TrimSpace(email))
	switch {
	case !userName.MatchString(name):
		return nil, Problem("a name is 1 to 32 letters, digits, dots, dashes or underscores")
	case !role.valid():
		return nil, Problem("a role is viewer or admin")
	case email != "" && !userEmail.MatchString(email):
		return nil, Problem("that is not an email address")
	case s.Find(name) != nil:
		return nil, Problem("that name is taken")
	case len(s.Users) >= maxUsers:
		return nil, Problem("there are too many accounts")
	}
	if email != "" && slices.ContainsFunc(s.Users, func(u User) bool { return u.Email == email }) {
		return nil, Problem("another account has that email")
	}
	s.Users = append(s.Users, User{ID: randomHex(16), Name: name, Email: email, Role: role, Epoch: 1, Created: now.UTC().Truncate(time.Second)})
	return &s.Users[len(s.Users)-1], nil
}

var errLastAdmin = Problem("this is the last admin who can sign in; make another one first")

// SetRole changes a role and ends the account's sessions: what a browser may do
// never changes under an open page.
func (s *State) SetRole(u *User, role Role) error {
	if !role.valid() {
		return Problem("a role is viewer or admin")
	}
	if u.Role == role {
		return nil
	}
	if err := s.keep(u, func() { u.Role = role }); err != nil {
		return err
	}
	s.end(u)
	return nil
}

// SetDisabled keeps an account but lets nobody in with it.
func (s *State) SetDisabled(u *User, disabled bool) error {
	if u.Disabled == disabled {
		return nil
	}
	if err := s.keep(u, func() { u.Disabled = disabled }); err != nil {
		return err
	}
	s.end(u)
	return nil
}

// SetProjects says which projects a viewer sees, and ends the account's sessions.
func (s *State) SetProjects(u *User, every bool, projects []Project) error {
	if every {
		projects = nil
	}
	if len(projects) > maxGrants {
		return Problem("that is too many projects; choose all of them instead")
	}
	projects = slices.Clone(projects)
	slices.SortFunc(projects, func(a, b Project) int { return strings.Compare(a.Slug+"\x00"+a.Root, b.Slug+"\x00"+b.Root) })
	projects = slices.Compact(projects)
	for _, g := range projects {
		if !namesProject(g.Slug, g.Root) {
			return Problem("that project is not in the project list")
		}
	}
	if u.Every != every || !slices.Equal(u.Projects, projects) {
		u.Every, u.Projects = every, projects
		s.end(u)
	}
	return nil
}

// SetEmail changes the address that a trusted proxy's assertion is matched with.
func (s *State) SetEmail(u *User, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email != "" && !userEmail.MatchString(email) {
		return Problem("that is not an email address")
	}
	for _, other := range s.Users {
		if email != "" && other.Email == email && other.ID != u.ID {
			return Problem("another account has that email")
		}
	}
	if u.Email != email {
		if err := s.keep(u, func() { u.Email = email }); err != nil {
			return err
		}
		s.end(u)
	}
	return nil
}

// Remove deletes an account and ends its sessions.
func (s *State) Remove(u *User) error {
	if s.enters(u) && s.admins() == 1 {
		return errLastAdmin
	}
	s.end(u)
	id := u.ID
	s.Users = slices.DeleteFunc(s.Users, func(one User) bool { return one.ID == id })
	return nil
}

// end signs an account out everywhere.
func (s *State) end(u *User) {
	u.Epoch++
	id := u.ID
	s.Sessions = slices.DeleteFunc(s.Sessions, func(one Session) bool { return one.User == id })
}

// SignOut ends every session of an account.
func (s *State) SignOut(u *User) { s.end(u) }

// NewInvite returns a code, once, with which the account sets a password. The
// password it had stops working at once.
func (s *State) NewInvite(u *User, now time.Time) string {
	code := randomCode(5, 4)
	u.Password = ""
	u.Invite = &Invite{Hash: hashCode(code), Scope: u.scope(), Expires: now.Add(inviteLife).UTC().Truncate(time.Second)}
	s.end(u)
	return code
}

// Reset is the recovery: a new code, and unless keep is set, no second factor
// and no passkey either. The command on this machine calls it for anybody, an
// admin in the browser for viewers and for people who never signed in.
func (s *State) Reset(u *User, keep bool, now time.Time) string {
	if !keep {
		u.TOTP, u.Passkeys = nil, nil
	}
	return s.NewInvite(u, now)
}

// SetPassword stores a new password and ends every session.
func (s *State) SetPassword(u *User, password string) error {
	if err := checkPassword(u.Name, password); err != nil {
		return err
	}
	encoded, err := hashPassword(password)
	if err != nil {
		return err
	}
	u.Password, u.Invite = encoded, nil
	s.end(u)
	return nil
}

func (s *State) alive(one *Session, now time.Time) *User {
	u := s.byID(one.User)
	if u == nil || u.Disabled || u.Epoch != one.Epoch {
		return nil
	}
	life, idle := limits(u.Role)
	if now.Before(one.Created.Add(-time.Minute)) || !now.Before(one.Created.Add(life)) || !now.Before(one.Seen.Add(idle)) {
		return nil
	}
	return u
}

func (s *State) prune(now time.Time) {
	s.Sessions = slices.DeleteFunc(s.Sessions, func(one Session) bool { return s.alive(&one, now) == nil })
}

// Close takes the address, the trusted service and the public pages away. The
// dashboard answers this machine only. Accounts stay, and nobody is signed in.
func (s *State) Close() {
	s.Config.URL, s.Config.Trusted, s.Config.Public.Enabled = "", nil, false
	s.Sessions = nil
}

// Copy is a State that may be changed without changing s.
func (s *State) Copy() *State {
	raw, err := json.Marshal(s)
	out := &State{}
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		return &State{Config: Config{Version: 1}}
	}
	return out
}
